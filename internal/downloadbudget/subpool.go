// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package downloadbudget

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// MaxSubpoolObjects allows MaxTieredClasses live pools plus an equal
	// bounded number of retiring pools during rename/rollover.
	MaxSubpoolObjects = 2 * MaxTieredClasses
	// MaxSubpoolReferences is the ordinary reference limit; first-source
	// progress can use at most two additional references per pool object.
	MaxSubpoolReferences = MaxTieredWaiters
)

var ErrUnknownSubpool = errors.New("download budget: unknown subpool")

// ErrGrantHeadroom means a pool publication would leave a protected source without
// a physical grant slot. Retrying cannot revoke or duplicate issued credit.
var ErrGrantHeadroom = errors.New("pacing pools require an available parent grant slot for each idle protected source; retry after existing grants settle")

var errWaiterHeadroom = errors.New("pacing pools require parent scheduler lanes for protected sources; retry after existing waiters clear")

func grantReservations(children []SubpoolPolicy) map[string]int64 {
	reservations := make(map[string]int64, len(children))
	for _, child := range children {
		if child.ReservedRateBytesPerSecond > 0 {
			reservations[child.Name] = child.ReservedRateBytesPerSecond
		}
	}
	return reservations
}

func protectedGrantSources(children []SubpoolPolicy) map[string]struct{} {
	if len(children) == 0 {
		return nil
	}
	sources := make(map[string]struct{}, len(children)+1)
	sources[globalParentSource] = struct{}{}
	for _, child := range children {
		sources[child.Name] = struct{}{}
	}
	return sources
}

// SubpoolPolicy is one canonical named child policy in a complete publication.
// ReservedRateBytesPerSecond is a scheduler entitlement when lending is
// enabled; it does not lower the child maximum rate.
type SubpoolPolicy struct {
	Name                       string
	Policy                     Policy
	ReservedRateBytesPerSecond int64
}

// SubpoolManager owns one aggregate parent across every publication and the
// bounded live/retiring child set. Lending starts disabled. It must not be
// copied. Configure serializes publications without queueing them; a
// concurrent publication gets ErrTransition. Existing child references
// remain settleable after removal.
type SubpoolManager struct {
	publishMu     sync.Mutex
	mu            sync.Mutex
	budget        *TieredBudget
	live          map[string]*Subpool
	objects       map[*Subpool]struct{}
	pending       map[string]struct{}
	parentPending bool
	pins          int
	closed        bool
	enabled       atomic.Bool
	everEnabled   bool // guarded by publishMu
	lendUnused    bool
}

// Subpool is a stable handle to one named child bucket. Tuning keeps the same
// handle and credit bucket; removal retires it and prevents new acquisitions.
// It must not be copied.
type Subpool struct {
	manager   *SubpoolManager
	name      string
	identity  *poolIdentity
	class     *ClassBudget
	refs      int
	transfers int
	responses int
	retired   bool
}

type poolIdentity struct{ _ byte }

type subpoolReference uint8

const (
	ordinaryReference subpoolReference = iota
	transferReference
	responseReference
)

// NewSubpoolManager creates the one aggregate parent used for all future
// publications. maxWaiters and maxOutstanding must each be at least three to
// reserve fair parent shares for direct-global and child sources. The parent
// starts with its normal initial burst; new child buckets created by Configure
// start with zero credit.
func NewSubpoolManager(parent Policy, maxWaiters, maxOutstanding int) (*SubpoolManager, error) {
	return newSubpoolManager(parent, maxWaiters, maxOutstanding, time.Now)
}

func newSubpoolManager(parent Policy, maxWaiters, maxOutstanding int, now func() time.Time) (*SubpoolManager, error) {
	budget, err := newTieredBudget(parent, maxWaiters, maxOutstanding, now)
	if err != nil {
		return nil, err
	}
	manager := &SubpoolManager{
		budget: budget, live: make(map[string]*Subpool), objects: make(map[*Subpool]struct{}),
		pending: make(map[string]struct{}),
	}
	budget.parent.subpools = manager
	return manager, nil
}

// Configure atomically tunes the shared parent and publishes a complete set of
// at most MaxTieredClasses named child policies. Names must match
// [a-z][a-z0-9_-]{0,31}. Existing names retain their bucket identity and
// accrued credit; removals retire their bucket until its references drain.
// Added child buckets start empty, preventing each publication from granting a
// new burst. The combined live and retiring object count is capped by
// MaxSubpoolObjects.
func (m *SubpoolManager) Configure(parent Policy, children []SubpoolPolicy) error {
	return m.configureCandidateWithLending(parent, children, false, nil, nil)
}

// ConfigureWithLending publishes a complete policy set and its lending mode.
// Reservations remain dormant while lending is disabled.
func (m *SubpoolManager) ConfigureWithLending(parent Policy, children []SubpoolPolicy, lendUnused bool) error {
	return m.configureCandidateWithLending(parent, children, false, &lendUnused, nil)
}

func validateSubpoolPolicies(parent Policy, children []SubpoolPolicy) (map[string]Policy, error) {
	if !parent.valid() || len(children) > MaxTieredClasses {
		return nil, ErrInvalid
	}
	candidate := make(map[string]Policy, len(children))
	var reservedTotal int64
	for _, child := range children {
		if !ValidSubpoolName(child.Name) || !child.Policy.valid() ||
			child.ReservedRateBytesPerSecond < 0 ||
			child.ReservedRateBytesPerSecond > child.Policy.Rate ||
			child.ReservedRateBytesPerSecond > parent.Rate {
			return nil, ErrInvalid
		}
		if _, exists := candidate[child.Name]; exists {
			return nil, ErrInvalid
		}
		if child.ReservedRateBytesPerSecond > parent.Rate-reservedTotal {
			return nil, ErrInvalid
		}
		reservedTotal += child.ReservedRateBytesPerSecond
		candidate[child.Name] = child.Policy
	}
	return candidate, nil
}

// RetiringPoolError identifies a name that cannot be published until the
// old pool's transfers and grants release their references.
type RetiringPoolError struct{ Name string }

func (e *RetiringPoolError) Error() string {
	return fmt.Sprintf("pacing pool %q is still retiring; retry after its existing work finishes", e.Name)
}

func (e *RetiringPoolError) Unwrap() error { return ErrTransition }

func (m *SubpoolManager) retiringNameLocked(candidate map[string]Policy) string {
	var name string
	for pool := range m.objects {
		if _, exists := candidate[pool.name]; pool.retired && exists && (name == "" || pool.name < name) {
			name = pool.name
		}
	}
	return name
}

// RetiringNames returns removed pools whose existing work has not drained.
func (m *SubpoolManager) RetiringNames() []string {
	m.mu.Lock()
	var names []string
	for pool := range m.objects {
		if pool.retired {
			names = append(names, pool.name)
		}
	}
	m.mu.Unlock()
	sort.Strings(names)
	return names
}

func (m *SubpoolManager) configureCandidateWithLending(parent Policy, children []SubpoolPolicy, publicationLocked bool, lendUnused, enabled *bool) error {
	candidate, err := validateSubpoolPolicies(parent, children)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(candidate))
	for name := range candidate {
		names = append(names, name)
	}
	sort.Strings(names)
	if !publicationLocked {
		if !m.publishMu.TryLock() {
			return ErrTransition
		}
		defer m.publishMu.Unlock()
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return ErrClosed
	}
	targetLending := m.lendUnused
	if lendUnused != nil {
		targetLending = *lendUnused
	}
	if name := m.retiringNameLocked(candidate); name != "" {
		m.mu.Unlock()
		return &RetiringPoolError{Name: name}
	}
	reclaim := 0
	for name, pool := range m.live {
		if _, retained := candidate[name]; !retained && pool.refs == 0 {
			reclaim++
		}
	}
	additions := 0
	for name := range candidate {
		if m.live[name] == nil {
			additions++
		}
	}
	if len(m.objects)-reclaim+additions > MaxSubpoolObjects {
		m.mu.Unlock()
		return ErrQueueFull
	}

	locked := make([]*Budget, 0, len(m.live)+1)
	m.budget.parent.mu.Lock()
	locked = append(locked, m.budget.parent)
	for _, name := range names {
		if pool := m.live[name]; pool != nil {
			pool.class.budget.mu.Lock()
			locked = append(locked, pool.class.budget)
		}
	}
	unlockBudgets := func() {
		for i := len(locked) - 1; i >= 0; i-- {
			locked[i].mu.Unlock()
		}
	}
	if err := publicationCheck(m.budget.parent, parent); err != nil {
		unlockBudgets()
		m.mu.Unlock()
		return err
	}
	reservations := grantReservations(children)
	grantOwners := protectedGrantSources(children)
	if !m.budget.arbiter.canStageWaiterOwnersLocked(grantOwners) {
		unlockBudgets()
		m.mu.Unlock()
		return errWaiterHeadroom
	}
	if m.budget.parent.maxOutstanding-m.budget.parent.outstanding < m.budget.arbiter.idleGrantOwnersLocked(grantOwners) {
		unlockBudgets()
		m.mu.Unlock()
		return ErrGrantHeadroom
	}
	for _, name := range names {
		if pool := m.live[name]; pool != nil {
			if err := publicationCheck(pool.class.budget, candidate[name]); err != nil {
				unlockBudgets()
				m.mu.Unlock()
				return err
			}
		}
	}

	newPools := make(map[string]*Subpool, additions)
	for _, name := range names {
		if m.live[name] != nil {
			continue
		}
		child, err := newChildBudget(candidate[name], m.budget.parent.now)
		if err != nil {
			unlockBudgets()
			m.mu.Unlock()
			return err
		}
		child.credit = 0
		child.recentCharges = &pacingChargeWindow{started: child.last}
		newPools[name] = &Subpool{
			manager: m, name: name, identity: new(poolIdentity),
			class: &ClassBudget{hierarchy: m.budget, name: name, budget: child},
		}
	}

	parentRateChanged := m.budget.parent.policy.Rate != parent.Rate
	m.budget.parent.reconfigureLocked(parent)
	if b := m.budget.parent; enabled != nil && *enabled && !m.everEnabled &&
		b.chargedBytes == 0 && b.outstanding == 0 && b.waiterCount() == 0 && b.transfers == 0 {
		b.credit = parent.Burst * scale
	}
	if publicationLocked {
		m.budget.arbiter.stageOwnersLocked(nil)
	}
	m.budget.parent.hasSubpools.Store(len(children) != 0)
	m.budget.arbiter.configureLocked(reservations, grantOwners, targetLending && len(children) != 0, parentRateChanged)
	m.budget.parent.retainPriorityKeysLocked(reservationKeys(reservations))
	m.lendUnused = targetLending
	for _, name := range names {
		if pool := m.live[name]; pool != nil {
			pool.class.budget.reconfigureLocked(candidate[name])
		}
	}

	var closeAfter []*Budget
	for name, pool := range m.live {
		if _, retained := candidate[name]; retained {
			continue
		}
		delete(m.live, name)
		pool.retired = true
		if pool.refs == 0 {
			delete(m.objects, pool)
			closeAfter = append(closeAfter, pool.class.budget)
		}
	}
	for name, pool := range newPools {
		m.live[name] = pool
		m.objects[pool] = struct{}{}
	}
	if enabled != nil {
		m.everEnabled = m.everEnabled || *enabled
		m.enabled.Store(*enabled)
	}
	unlockBudgets()
	m.mu.Unlock()
	for _, budget := range closeAfter {
		budget.Close()
	}
	return nil
}

func reservationKeys(reservations map[string]int64) map[string]struct{} {
	keys := make(map[string]struct{}, len(reservations))
	for name := range reservations {
		keys[name] = struct{}{}
	}
	return keys
}

// SubpoolConfiguration holds the publication reservation for one complete
// parent/child policy set. The candidate is invisible until CommitWith runs.
type SubpoolConfiguration struct {
	manager       *SubpoolManager
	parent        Policy
	children      []SubpoolPolicy
	pending       []string
	protected     []*Budget
	parentChanged bool
	continuous    bool
	enabled       *bool
	lendUnused    *bool
	committed     bool
	released      bool
}

// PrepareConfiguration validates and reserves a complete candidate without
// changing live membership or policy. Only names being added or removed are
// fenced until Release; tuning keeps retained pool identities selectable.
func (m *SubpoolManager) PrepareConfiguration(parent Policy, children []SubpoolPolicy) (*SubpoolConfiguration, error) {
	return m.prepareConfiguration(parent, children, nil)
}

// PrepareConfigurationWithLending reserves a policy publication and lending
// mode change without exposing either until CommitWith.
func (m *SubpoolManager) PrepareConfigurationWithLending(parent Policy, children []SubpoolPolicy, lendUnused bool) (*SubpoolConfiguration, error) {
	return m.prepareConfiguration(parent, children, &lendUnused)
}

func (m *SubpoolManager) prepareConfiguration(parent Policy, children []SubpoolPolicy, lendUnused *bool) (*SubpoolConfiguration, error) {
	candidate, err := validateSubpoolPolicies(parent, children)
	if err != nil {
		return nil, err
	}
	pendingSet := make(map[string]struct{})
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrClosed
	}
	if name := m.retiringNameLocked(candidate); name != "" {
		m.mu.Unlock()
		return nil, &RetiringPoolError{Name: name}
	}
	for name := range m.live {
		_, retained := candidate[name]
		if !retained {
			pendingSet[name] = struct{}{}
		}
	}
	for name := range candidate {
		if m.live[name] == nil {
			pendingSet[name] = struct{}{}
		}
	}
	for name := range pendingSet {
		if _, alreadyPending := m.pending[name]; alreadyPending {
			m.mu.Unlock()
			return nil, ErrTransition
		}
	}
	reclaim := 0
	for name, pool := range m.live {
		if _, pending := pendingSet[name]; pending && pool.refs == 0 {
			reclaim++
		}
	}
	additions := 0
	for name := range candidate {
		if m.live[name] == nil {
			additions++
		}
	}
	if len(m.objects)-reclaim+additions > MaxSubpoolObjects {
		m.mu.Unlock()
		return nil, ErrQueueFull
	}
	names := make([]string, 0, len(candidate))
	for name := range candidate {
		names = append(names, name)
	}
	sort.Strings(names)
	locked := make([]*Budget, 0, len(names)+1)
	m.budget.parent.mu.Lock()
	locked = append(locked, m.budget.parent)
	for _, name := range names {
		if pool := m.live[name]; pool != nil {
			pool.class.budget.mu.Lock()
			locked = append(locked, pool.class.budget)
		}
	}
	var checkErr error
	if checkErr = publicationCheck(m.budget.parent, parent); checkErr == nil {
		for _, name := range names {
			if pool := m.live[name]; pool != nil {
				if checkErr = publicationCheck(pool.class.budget, candidate[name]); checkErr != nil {
					break
				}
			}
		}
	}
	parentChanged := m.budget.parent.policy != parent
	var grantGuard map[string]struct{}
	if checkErr == nil && len(children) != 0 {
		// The old policy still serves during preparation. Guard the union
		// so a publication cannot consume a live source's last lane.
		grantGuard = protectedGrantSources(children)
		maps.Copy(grantGuard, m.budget.arbiter.grantOwners)
		if !m.budget.arbiter.canStageWaiterOwnersLocked(grantGuard) {
			checkErr = errWaiterHeadroom
		} else if m.budget.parent.maxOutstanding-m.budget.parent.outstanding < m.budget.arbiter.idleGrantOwnersLocked(grantGuard) {
			checkErr = ErrGrantHeadroom
		}
	}
	if checkErr == nil {
		if !m.publishMu.TryLock() {
			checkErr = ErrTransition
		} else {
			m.budget.parent.pendingBurst = parent.Burst
			m.budget.arbiter.stageOwnersLocked(grantGuard)
			for _, name := range names {
				if pool := m.live[name]; pool != nil {
					pool.class.budget.pendingBurst = candidate[name].Burst
				}
			}
		}
	}
	for i := len(locked) - 1; i >= 0; i-- {
		locked[i].mu.Unlock()
	}
	if checkErr != nil {
		m.mu.Unlock()
		return nil, checkErr
	}
	for name := range pendingSet {
		m.pending[name] = struct{}{}
	}
	m.mu.Unlock()
	pending := make([]string, 0, len(pendingSet))
	for name := range pendingSet {
		pending = append(pending, name)
	}
	sort.Strings(pending)
	return &SubpoolConfiguration{
		manager: m, parent: parent,
		children: append([]SubpoolPolicy(nil), children...), pending: pending, protected: locked,
		parentChanged: parentChanged, lendUnused: lendUnused,
	}, nil
}

// CommitWith publishes the complete policy and invokes publish before changed
// pool names become selectable. publish must be a no-fail, non-blocking swap.
func (p *SubpoolConfiguration) CommitWith(publish func()) {
	if p == nil || p.released || p.committed {
		panic("download budget: invalid subpool configuration commit")
	}
	if p.parentChanged && !p.continuous {
		p.manager.mu.Lock()
		p.manager.parentPending = true
		p.manager.mu.Unlock()
	}
	if err := p.manager.configureCandidateWithLending(p.parent, p.children, true, p.lendUnused, p.enabled); err != nil {
		panic("download budget: prepared subpool configuration became invalid: " + err.Error())
	}
	if publish != nil {
		publish()
	}
	p.manager.mu.Lock()
	for _, name := range p.pending {
		delete(p.manager.pending, name)
	}
	p.manager.parentPending = false
	p.manager.mu.Unlock()
	p.committed = true
}

// KeepAdmissionOpen allows in-place tuning to be observed by requests on
// either side of publication when the enabled direction and routes are unchanged.
func (p *SubpoolConfiguration) KeepAdmissionOpen() {
	if p == nil || p.released || p.committed || len(p.pending) != 0 {
		panic("download budget: invalid continuous subpool tuning")
	}
	p.continuous = true
}

// SetEnabled records whether the published generation uses this direction's
// budget. It changes observability state only; pacing selection remains pinned
// to the serving generation.
func (p *SubpoolConfiguration) SetEnabled(enabled bool) {
	if p == nil || p.released || p.committed {
		panic("download budget: invalid subpool configuration update")
	}
	p.enabled = new(bool)
	*p.enabled = enabled
}

// Release aborts an unpublished candidate or completes a committed one.
func (p *SubpoolConfiguration) Release() {
	if p == nil || p.released {
		return
	}
	m := p.manager
	m.mu.Lock()
	for _, budget := range p.protected {
		budget.mu.Lock()
		budget.pendingBurst = 0
		if budget == m.budget.parent {
			m.budget.arbiter.stageOwnersLocked(nil)
			m.budget.arbiter.pumpLocked()
			budget.wakeSelected()
		}
		budget.mu.Unlock()
	}
	for _, name := range p.pending {
		delete(m.pending, name)
	}
	m.parentPending = false
	p.released = true
	m.mu.Unlock()
	m.publishMu.Unlock()
}

func publicationCheck(b *Budget, policy Policy) error {
	if b.closed {
		return ErrClosed
	}
	if b.pendingDone != nil {
		return ErrTransition
	}
	if policy.Burst < b.minimumBurst {
		return ErrInvalid
	}
	return nil
}

// Select returns the current handle for an exact canonical name. A handle
// selected before removal cannot start a new acquisition after that removal.
func (m *SubpoolManager) Select(name string) (*Subpool, error) {
	return m.SelectFromBindings(name, nil)
}

// PoolBindings captures pool identities, not ownership or mutable policies.
type PoolBindings struct {
	pools map[string]*poolIdentity
}

func (m *SubpoolManager) SnapshotBindings() *PoolBindings {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.live) == 0 {
		return nil
	}
	identities := make(map[string]*poolIdentity, len(m.live))
	for name, pool := range m.live {
		identities[name] = pool.identity
	}
	return &PoolBindings{pools: identities}
}

// SelectFromBindings cannot resolve a retired name to a different object.
// A nil snapshot is used by callers without a pinned serving generation.
func (m *SubpoolManager) SelectFromBindings(name string, bindings *PoolBindings) (*Subpool, error) {
	if !ValidSubpoolName(name) {
		return nil, ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.selectFromBindingsLocked(name, bindings)
}

func (m *SubpoolManager) selectFromBindingsLocked(name string, bindings *PoolBindings) (*Subpool, error) {
	if bindings != nil {
		if pool := m.live[name]; pool == nil || bindings.pools[name] != pool.identity {
			return nil, ErrScopedTransition
		}
	}
	return m.selectLocked(name)
}

type GenerationPoolBindings struct {
	Download, Upload *PoolBindings
}

type generationPoolBindingsKey struct{}

func WithGenerationPoolBindings(ctx context.Context, bindings GenerationPoolBindings) context.Context {
	if bindings.Download == nil && bindings.Upload == nil {
		return ctx
	}
	return context.WithValue(ctx, generationPoolBindingsKey{}, bindings)
}

func GenerationPoolBindingsFrom(ctx context.Context) GenerationPoolBindings {
	bindings, _ := ctx.Value(generationPoolBindingsKey{}).(GenerationPoolBindings)
	return bindings
}

func (m *SubpoolManager) selectLocked(name string) (*Subpool, error) {
	if m.closed {
		return nil, ErrClosed
	}
	if _, pending := m.pending[name]; pending {
		return nil, ErrTransition
	}
	pool := m.live[name]
	if pool == nil {
		return nil, ErrUnknownSubpool
	}
	return pool, nil
}

// SelectGlobal uses the original flat scheduler when no named pools are live.
// Both paths debit the same parent, including across configuration changes.
func (m *SubpoolManager) SelectGlobal() (PacingBudget, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, ErrClosed
	}
	if m.parentPending {
		return nil, ErrTransition
	}
	if len(m.live) == 0 {
		return m.budget.parent, nil
	}
	return m, nil
}

// ValidSubpoolName reports whether name is a canonical pacing pool selector.
func ValidSubpoolName(name string) bool {
	if len(name) == 0 || len(name) > maxClassNameBytes || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func (p *Subpool) Name() string { return p.name }

func (p *Subpool) Snapshot() Snapshot { return p.class.budget.Snapshot() }

// Acquire reserves the named child before the shared parent.
func (p *Subpool) Acquire(ctx context.Context, want int64) (*SubpoolGrant, error) {
	return p.acquire(ctx, want, 0, false)
}

// AcquireAtLeast reserves at least minimum bytes at both tiers.
func (p *Subpool) AcquireAtLeast(ctx context.Context, want, minimum int64) (*SubpoolGrant, error) {
	if minimum <= 0 || minimum > want || minimum > MaxChunk {
		return nil, ErrInvalid
	}
	return p.acquire(ctx, want, minimum, false)
}

func (p *Subpool) AcquireFramed(ctx context.Context, want int64) (*SubpoolGrant, error) {
	return p.acquireFramed(ctx, want, false)
}

func (p *Subpool) acquire(ctx context.Context, want, minimum int64, retained bool) (*SubpoolGrant, error) {
	if err := p.manager.pin(p, retained, ordinaryReference); err != nil {
		return nil, err
	}
	grant, err := p.manager.budget.acquire(ctx, p.class.budget, nil, p.name, want, minimum, false)
	if err != nil {
		p.manager.unpin(p, ordinaryReference)
		return nil, err
	}
	return &SubpoolGrant{pool: p, grant: grant}, nil
}

func (p *Subpool) acquireFramed(ctx context.Context, want int64, retained bool) (*SubpoolGrant, error) {
	if err := p.manager.pin(p, retained, ordinaryReference); err != nil {
		return nil, err
	}
	grant, err := p.manager.budget.acquireMode(
		ctx, p.class.budget, nil, p.name, want, want, false, true,
	)
	if err != nil {
		p.manager.unpin(p, ordinaryReference)
		return nil, err
	}
	return &SubpoolGrant{pool: p, grant: grant}, nil
}

// SubpoolGrant retains its child object until its composite grant is settled.
// It must not be copied.
type SubpoolGrant struct {
	pool    *Subpool
	grant   *TieredGrant
	mu      sync.Mutex
	settled bool
}

func (g *SubpoolGrant) Size() int64 { return g.grant.Size() }

func (g *SubpoolGrant) Settle(actualBytes int64) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.settled {
		return ErrSettled
	}
	if err := g.grant.Settle(actualBytes); err != nil {
		return err
	}
	g.settled = true
	if g.pool != nil {
		g.pool.manager.unpin(g.pool, ordinaryReference)
	}
	return nil
}

// ReserveTransfer reserves child and parent slots and retains the child object
// until Release. A slot reserved before retirement may finish its transfer.
func (p *Subpool) ReserveTransfer() (*SubpoolTransferSlot, error) {
	return p.reserveTransfer(false)
}

func (p *Subpool) reserveTransfer(retained bool) (*SubpoolTransferSlot, error) {
	if err := p.manager.pin(p, retained, transferReference); err != nil {
		return nil, err
	}
	slot, err := p.class.ReserveTransfer()
	if err != nil {
		p.manager.unpin(p, transferReference)
		return nil, err
	}
	// A busy slot releases its reference only after settlement, even if the
	// caller closes the transfer in parallel with its final acquisition.
	slot.onFree = func() { p.manager.unpin(p, transferReference) }
	return &SubpoolTransferSlot{slot: slot}, nil
}

// SubpoolTransferSlot is a lifecycle-pinned tiered transfer slot. It must not
// be copied.
type SubpoolTransferSlot struct {
	slot *TieredTransferSlot
}

func (s *SubpoolTransferSlot) Acquire(ctx context.Context, want int64) (*SubpoolGrant, error) {
	return s.acquire(ctx, want, 0)
}

func (s *SubpoolTransferSlot) AcquireAtLeast(ctx context.Context, want, minimum int64) (*SubpoolGrant, error) {
	if minimum <= 0 || minimum > want || minimum > MaxChunk {
		return nil, ErrInvalid
	}
	return s.acquire(ctx, want, minimum)
}

func (s *SubpoolTransferSlot) AcquireFramed(ctx context.Context, want int64) (*SubpoolGrant, error) {
	grant, err := s.slot.AcquireFramed(ctx, want)
	if err != nil {
		return nil, err
	}
	return &SubpoolGrant{grant: grant}, nil
}

func (s *SubpoolTransferSlot) acquire(ctx context.Context, want, minimum int64) (*SubpoolGrant, error) {
	grant, err := s.slot.acquire(ctx, want, minimum)
	if err != nil {
		return nil, err
	}
	return &SubpoolGrant{grant: grant}, nil
}

func (s *SubpoolTransferSlot) Release() { s.slot.Release() }

// ProtectMinimumBurst keeps a removed child alive until the lease is released.
func (p *Subpool) ProtectMinimumBurst(minimum int64) (*SubpoolBurstLease, error) {
	if err := p.manager.pin(p, false, ordinaryReference); err != nil {
		return nil, err
	}
	lease, err := p.class.ProtectMinimumBurst(minimum)
	if err != nil {
		p.manager.unpin(p, ordinaryReference)
		return nil, err
	}
	return &SubpoolBurstLease{pool: p, lease: lease}, nil
}

// SubpoolBurstLease is a lifecycle-pinned burst protection. It must not be
// copied.
type SubpoolBurstLease struct {
	pool  *Subpool
	lease *TieredBurstLease
	once  sync.Once
}

func (l *SubpoolBurstLease) Release() {
	l.once.Do(func() {
		l.lease.Release()
		l.pool.manager.unpin(l.pool, ordinaryReference)
	})
}

func (m *SubpoolManager) pin(pool *Subpool, allowRetired bool, reference subpoolReference) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pinLocked(pool, allowRetired, reference)
}

func (m *SubpoolManager) pinLocked(pool *Subpool, allowRetired bool, reference subpoolReference) error {
	if m.closed {
		return ErrClosed
	}
	if _, pending := m.pending[pool.name]; pending && !allowRetired {
		return ErrTransition
	}
	if _, exists := m.objects[pool]; !exists {
		return ErrClosed
	}
	if allowRetired {
		if !pool.retired && m.live[pool.name] != pool {
			return ErrClosed
		}
	} else if pool.retired || m.live[pool.name] != pool {
		return ErrClosed
	}
	if m.pins >= MaxSubpoolReferences {
		firstTransfer := reference == transferReference && pool.transfers == 0
		firstResponse := reference == responseReference && pool.responses == 0
		if (!firstTransfer && !firstResponse) || m.pins >= MaxSubpoolReferences+2*MaxSubpoolObjects {
			m.budget.parent.mu.Lock()
			m.budget.parent.rejectQueueLocked()
			m.budget.parent.mu.Unlock()
			return &tierError{"parent", ErrQueueFull}
		}
	}
	m.pins++
	pool.refs++
	switch reference {
	case transferReference:
		pool.transfers++
	case responseReference:
		pool.responses++
	}
	return nil
}

func (m *SubpoolManager) unpin(pool *Subpool, reference subpoolReference) {
	m.mu.Lock()
	pool.refs--
	m.pins--
	switch reference {
	case transferReference:
		pool.transfers--
	case responseReference:
		pool.responses--
	}
	var closeBudget *Budget
	if pool.retired && pool.refs == 0 {
		delete(m.objects, pool)
		closeBudget = pool.class.budget
	}
	m.mu.Unlock()
	if closeBudget != nil {
		closeBudget.Close()
	}
}

// Acquire reserves directly from the shared parent, without a named child.
func (m *SubpoolManager) Acquire(ctx context.Context, want int64) (*TieredGrant, error) {
	if m.isClosed() || m.isParentPending() {
		if m.isClosed() {
			return nil, ErrClosed
		}
		return nil, ErrTransition
	}
	return m.budget.Acquire(ctx, want)
}

func (m *SubpoolManager) AcquireAtLeast(ctx context.Context, want, minimum int64) (*TieredGrant, error) {
	if m.isClosed() || m.isParentPending() {
		if m.isClosed() {
			return nil, ErrClosed
		}
		return nil, ErrTransition
	}
	return m.budget.AcquireAtLeast(ctx, want, minimum)
}

func (m *SubpoolManager) AcquireFramed(ctx context.Context, want int64) (*TieredGrant, error) {
	if m.isClosed() || m.isParentPending() {
		if m.isClosed() {
			return nil, ErrClosed
		}
		return nil, ErrTransition
	}
	return m.budget.AcquireFramed(ctx, want)
}

func (m *SubpoolManager) ReserveTransfer() (*TieredTransferSlot, error) {
	if m.isClosed() {
		return nil, ErrClosed
	}
	if m.isParentPending() {
		return nil, ErrTransition
	}
	return m.budget.ReserveTransfer()
}

func (m *SubpoolManager) ProtectMinimumBurst(minimum int64) (*TieredBurstLease, error) {
	if m.isClosed() {
		return nil, ErrClosed
	}
	if m.isParentPending() {
		return nil, ErrTransition
	}
	return m.budget.ProtectMinimumBurst(minimum)
}

func (m *SubpoolManager) Snapshot() Snapshot { return m.budget.Snapshot() }

// SubpoolSnapshot reports accounting for one live named child.
// ReservedDemandReadyEvents counts an owner becoming schedulable while
// another source held a parent permit; it does not prove capacity was reclaimed.
type SubpoolSnapshot struct {
	Name string
	Snapshot
	ReservedRateBytesPerSecond       int64
	ReservedDemandReadyEvents        uint64
	LastReservedDemandReady          time.Time
	LastShareReduction               time.Time
	LastShareReductionBytesPerSecond int64
	SettledBytesPerSecond            *uint64
}

// ThroughputWindowSeconds counts the most recent complete one-second buckets,
// excluding the current partial bucket.
const ThroughputWindowSeconds = 30

type pacingChargeWindow struct {
	started time.Time
	cells   [ThroughputWindowSeconds + 1]struct {
		second int64
		bytes  uint64
	}
}

func (w *pacingChargeWindow) add(now time.Time, bytes uint64) {
	second := max(0, int64(now.Sub(w.started)/time.Second))
	cell := &w.cells[second%int64(len(w.cells))]
	if cell.second != second {
		cell.second, cell.bytes = second, 0
	}
	cell.bytes += bytes
}

func (w *pacingChargeWindow) rate(now time.Time) *uint64 {
	second := int64(now.Sub(w.started) / time.Second)
	if second < ThroughputWindowSeconds {
		return nil
	}
	var bytes uint64
	for _, cell := range w.cells {
		if cell.second >= second-ThroughputWindowSeconds && cell.second < second {
			bytes += cell.bytes
		}
	}
	rate := bytes / ThroughputWindowSeconds
	return &rate
}

// LiveSubpoolSnapshots omits retired pools even while their grants settle.
func (m *SubpoolManager) LiveSubpoolSnapshots() []SubpoolSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.liveSubpoolSnapshotsLocked()
}

// SubpoolRuntimeSnapshot describes one published policy. Accounting counters
// are sampled from live budgets while the publication is pinned.
type SubpoolRuntimeSnapshot struct {
	Parent     Snapshot
	Enabled    bool
	LendUnused bool
	Subpools   []SubpoolSnapshot
}

func (m *SubpoolManager) RuntimeSnapshot() SubpoolRuntimeSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	enabled := m.enabled.Load()
	return SubpoolRuntimeSnapshot{
		Parent: m.budget.Snapshot(), Enabled: enabled,
		LendUnused: enabled && m.lendUnused && len(m.live) != 0,
		Subpools:   m.liveSubpoolSnapshotsLocked(),
	}
}

func (m *SubpoolManager) liveSubpoolSnapshotsLocked() []SubpoolSnapshot {
	if len(m.live) == 0 {
		return nil
	}
	names := make([]string, 0, len(m.live))
	for name := range m.live {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]SubpoolSnapshot, 0, len(names))
	arbiter := m.budget.arbiter
	arbiter.parent.mu.Lock()
	for _, name := range names {
		evidence := arbiter.reservedDemand[name]
		out = append(out, SubpoolSnapshot{
			Name: name, ReservedRateBytesPerSecond: arbiter.reservations[name],
			ReservedDemandReadyEvents: evidence.events, LastReservedDemandReady: evidence.last,
			LastShareReduction: evidence.lastShareReduction, LastShareReductionBytesPerSecond: evidence.lastRateReduction,
		})
	}
	arbiter.parent.mu.Unlock()
	for i := range out {
		b := m.live[out[i].Name].class.budget
		b.mu.Lock()
		now := b.now()
		out[i].Snapshot = b.snapshotLocked(now)
		out[i].SettledBytesPerSecond = b.recentCharges.rate(now)
		b.mu.Unlock()
	}
	return out
}

func (m *SubpoolManager) Enabled() bool { return m.enabled.Load() }

func (m *SubpoolManager) LendingEnabled() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lendUnused && len(m.live) != 0
}

func (m *SubpoolManager) isClosed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed
}

func (m *SubpoolManager) isParentPending() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.parentPending
}

// Close rejects new publications, selections and acquisitions. Existing grants
// remain settleable and pinned child objects are retired as their references
// are released.
func (m *SubpoolManager) Close() {
	m.publishMu.Lock()
	defer m.publishMu.Unlock()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	for name, pool := range m.live {
		delete(m.live, name)
		pool.retired = true
	}
	pools := make([]*Subpool, 0, len(m.objects))
	for pool := range m.objects {
		if pool.refs == 0 {
			delete(m.objects, pool)
		}
		pools = append(pools, pool)
	}
	m.mu.Unlock()
	m.budget.Close()
	for _, pool := range pools {
		pool.class.budget.Close()
	}
}
