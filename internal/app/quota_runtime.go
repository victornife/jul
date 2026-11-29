// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/observability"
	"jul/internal/quota"
	"jul/internal/router"
)

type quotaRuntime struct {
	mu       sync.Mutex
	policies map[string]*quotaPolicyState
}

type quotaPolicyState struct {
	enforce    *quota.Coordinator
	observe    *quota.Coordinator
	decisions  *quotaDecisionCounters
	security   [sha256.Size]byte
	mode       string
	active     bool
	policy     quota.Policy
	maxCallers int
	scopes     map[quotaScopeKey]*quotaScopeState
}

type quotaBinding struct {
	state      *quotaPolicyState
	version    atomic.Uint64
	mode       string
	name       string
	maxCallers int
	policy     quota.Policy
	principals map[quotaPrincipalKey]string
	pools      []quotaPool
	scope      *atomic.Bool
}

type quotaScopeKey struct {
	listen string
	names  string
}

type quotaScopeState struct {
	security [sha256.Size]byte
	fence    *atomic.Bool
}

type quotaPrincipalKey struct {
	method  string
	domain  string
	issuer  string
	subject string
}

type quotaPool struct {
	prefix netip.Prefix
	class  string
}

type quotaCandidate struct {
	runtime       *quotaRuntime
	reclaim       []string
	publishAt     time.Time
	next          map[string]*quotaPolicyState
	bindings      map[string]*quotaBinding
	changes       map[string]bool
	updates       map[string]bool
	scopeBindings map[string]map[quotaScopeKey]*quotaBinding
	serverScopes  map[int]quotaScopeKey
	invalidate    map[*atomic.Bool]bool
	done          bool
}

// The registry holds eight active policies plus one retired identity so one
// replacement can publish before old depleted state becomes safely evictable.
const maxQuotaPolicyStates = 9

func newQuotaRuntime() *quotaRuntime {
	return &quotaRuntime{policies: make(map[string]*quotaPolicyState)}
}

func (r *quotaRuntime) prepare(c *config.Config, gen *Generation) (*quotaCandidate, error) {
	if r == nil && len(c.QuotaPolicies) == 0 {
		return nil, nil
	}
	if r == nil {
		return nil, fmt.Errorf("quota policies are configured but the process quota runtime is unavailable")
	}

	r.mu.Lock()
	if len(c.QuotaPolicies) == 0 && len(r.policies) == 0 {
		r.mu.Unlock()
		return nil, nil
	}
	candidate := &quotaCandidate{
		runtime:       r,
		next:          make(map[string]*quotaPolicyState, len(c.QuotaPolicies)),
		bindings:      make(map[string]*quotaBinding, len(c.QuotaPolicies)),
		changes:       make(map[string]bool, len(c.QuotaPolicies)),
		updates:       make(map[string]bool, len(c.QuotaPolicies)),
		scopeBindings: make(map[string]map[quotaScopeKey]*quotaBinding, len(c.QuotaPolicies)),
		serverScopes:  make(map[int]quotaScopeKey, len(c.Servers)),
		invalidate:    make(map[*atomic.Bool]bool),
	}
	fail := func(err error) (*quotaCandidate, error) {
		r.mu.Unlock()
		return nil, err
	}

	for i, server := range c.Servers {
		candidate.serverScopes[i] = quotaServerScope(server)
	}
	upstreams := IndexUpstreams(c.Upstreams)
	for name, cfg := range c.QuotaPolicies {
		policy := quotaPolicy(cfg)
		security, err := quotaSecurityFingerprintScoped(c, name, cfg, gen, upstreams, nil)
		if err != nil {
			return fail(fmt.Errorf("quota_policies.%s security fingerprint: %w", name, err))
		}
		current := r.policies[name]
		changed := current != nil && current.security != security
		update := current != nil && (!current.active || changed ||
			current.maxCallers != cfg.MaxCallers || current.policy.Application != policy.Application ||
			!maps.Equal(current.policy.Classes, policy.Classes) || !maps.Equal(current.policy.Operations, policy.Operations))
		var state *quotaPolicyState
		if current == nil {
			enforce, err := quota.NewCoordinator(policy, cfg.MaxCallers)
			if err != nil {
				return fail(fmt.Errorf("quota_policies.%s: %w", name, err))
			}
			observe, err := quota.NewCoordinator(policy, cfg.MaxCallers)
			if err != nil {
				return fail(fmt.Errorf("quota_policies.%s observe state: %w", name, err))
			}
			if err := enforce.ShareOperationCapacityFrom(observe); err != nil {
				return fail(fmt.Errorf("quota_policies.%s operation capacity state: %w", name, err))
			}
			state = &quotaPolicyState{
				enforce:   enforce,
				observe:   observe,
				decisions: &quotaDecisionCounters{},
			}
		} else {
			if update {
				if err := current.enforce.CheckReconfigure(policy, cfg.MaxCallers); err != nil {
					return fail(fmt.Errorf("quota_policies.%s enforcement state: %w", name, err))
				}
				if err := current.observe.CheckReconfigure(policy, cfg.MaxCallers); err != nil {
					return fail(fmt.Errorf("quota_policies.%s observation state: %w", name, err))
				}
			}
			if changed && (current.enforce.AuthorizationVersion() == ^uint64(0) ||
				current.observe.AuthorizationVersion() == ^uint64(0)) {
				return fail(fmt.Errorf("quota_policies.%s authorization version exhausted", name))
			}
			state = &quotaPolicyState{
				enforce:   current.enforce,
				observe:   current.observe,
				decisions: current.decisions,
			}
		}
		state.security = security
		state.mode = cfg.Mode
		state.policy = policy
		state.maxCallers = cfg.MaxCallers
		state.scopes = make(map[quotaScopeKey]*quotaScopeState)
		candidate.next[name] = state
		candidate.changes[name] = changed
		candidate.updates[name] = update
		candidate.scopeBindings[name] = make(map[quotaScopeKey]*quotaBinding)
		for i, srv := range c.Servers {
			participates := false
			for _, loc := range srv.Locations {
				if loc.QuotaPolicy == name {
					participates = true
					break
				}
			}
			key := candidate.serverScopes[i]
			if !participates || state.scopes[key] != nil {
				continue
			}
			scopeSecurity, err := quotaSecurityFingerprintScoped(c, name, cfg, gen, upstreams, &key)
			if err != nil {
				return fail(fmt.Errorf("quota_policies.%s routing scope fingerprint: %w", name, err))
			}
			var scope *quotaScopeState
			if current != nil {
				scope = current.scopes[key]
			}
			if scope == nil || scope.security != scopeSecurity {
				fence := &atomic.Bool{}
				fence.Store(true)
				scope = &quotaScopeState{security: scopeSecurity, fence: fence}
			}
			state.scopes[key] = scope
			binding, err := newQuotaBinding(name, cfg, policy, state)
			if err != nil {
				return fail(fmt.Errorf("quota_policies.%s: %w", name, err))
			}
			binding.scope = scope.fence
			candidate.scopeBindings[name][key] = binding
			if candidate.bindings[name] == nil {
				candidate.bindings[name] = binding
			}
		}
		if current != nil {
			for key, old := range current.scopes {
				if state.scopes[key] != old {
					candidate.invalidate[old.fence] = true
					candidate.updates[name] = true
				}
			}
		}
		if candidate.bindings[name] == nil {
			binding, err := newQuotaBinding(name, cfg, policy, state)
			if err != nil {
				return fail(fmt.Errorf("quota_policies.%s: %w", name, err))
			}
			candidate.bindings[name] = binding
		}
	}

	for i, server := range c.Servers {
		for j, location := range server.Locations {
			if location.QuotaPolicy != "" && candidate.BindingForServer(location.QuotaPolicy, i) == nil {
				return fail(fmt.Errorf("servers[%d].locations[%d]: quota policy %q has no routing-scope binding", i, j, location.QuotaPolicy))
			}
		}
	}

	for name, current := range r.policies {
		if _, retained := candidate.next[name]; retained {
			continue
		}
		if !current.active {
			continue
		}
		if current.enforce.AuthorizationVersion() == ^uint64(0) ||
			current.observe.AuthorizationVersion() == ^uint64(0) {
			return fail(fmt.Errorf("removed quota policy %q authorization version exhausted", name))
		}
	}
	candidate.reclaim = candidate.refilledOutgoingPolicies(time.Time{})
	if err := candidate.checkPolicyCapacity(); err != nil {
		return fail(err)
	}
	return candidate, nil
}

func (c *quotaCandidate) refilledOutgoingPolicies(now time.Time) []string {
	var reclaim []string
	for name, state := range c.runtime.policies {
		if _, retained := c.next[name]; retained {
			continue
		}
		enforceFull, _ := state.enforce.RefillStatusAt(now)
		if !enforceFull {
			continue
		}
		observeFull, _ := state.observe.RefillStatusAt(now)
		if observeFull {
			reclaim = append(reclaim, name)
		}
	}
	return reclaim
}

func (c *quotaCandidate) checkPolicyCapacity() error {
	r := c.runtime
	additions := 0
	for name := range c.next {
		if r.policies[name] == nil {
			additions++
		}
	}
	if len(r.policies)-len(c.reclaim)+additions <= maxQuotaPolicyStates {
		return nil
	}
	var (
		blocker string
		wait    time.Duration
	)
	names := make([]string, 0, len(r.policies))
	for name := range r.policies {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		state := r.policies[name]
		if _, retained := c.next[name]; retained || slices.Contains(c.reclaim, name) {
			continue
		}
		_, enforceWait := state.enforce.RefillStatus()
		_, observeWait := state.observe.RefillStatus()
		candidateWait := enforceWait
		if observeWait > candidateWait {
			candidateWait = observeWait
		}
		if blocker == "" || candidateWait < wait {
			blocker, wait = name, candidateWait
		}
	}
	if blocker == "" {
		return fmt.Errorf("quota policy registry is bounded at %d remembered policies; cannot reserve %d additional identities while all entries are active", maxQuotaPolicyStates, additions)
	}
	kind := "retired"
	if r.policies[blocker].active {
		kind = "outgoing"
	}
	return fmt.Errorf("quota policy registry is bounded at %d remembered policies; %s policy %q is still depleted and may be safely evicted in approximately %s", maxQuotaPolicyStates, kind, blocker, wait.Round(time.Millisecond))
}

func (c *quotaCandidate) Binding(name string) *quotaBinding {
	if c == nil {
		return nil
	}
	return c.bindings[name]
}

func (c *quotaCandidate) BindingForServer(name string, serverIndex int) *quotaBinding {
	if c == nil {
		return nil
	}
	return c.scopeBindings[name][c.serverScopes[serverIndex]]
}

func (c *quotaCandidate) pauseAndCheck() (func(), error) {
	return c.pauseAndCheckClientAuth(nil)
}

func (c *quotaCandidate) pauseAndCheckClientAuth(changed func(string) bool) (func(), error) {
	if changed != nil {
		for name, scopes := range c.next {
			old := c.runtime.policies[name]
			if old == nil {
				continue
			}
			for key, scope := range scopes.scopes {
				if !changed(key.listen) {
					continue
				}
				if prior := old.scopes[key]; prior != nil && prior == scope {
					fence := &atomic.Bool{}
					fence.Store(true)
					scopes.scopes[key] = &quotaScopeState{security: scope.security, fence: fence}
					c.scopeBindings[name][key].scope = fence
					c.invalidate[prior.fence] = true
				}
				c.updates[name] = true
			}
		}
	}
	names := make([]string, 0, len(c.runtime.policies))
	for name := range c.runtime.policies {
		if _, retained := c.next[name]; retained {
			if c.updates[name] {
				names = append(names, name)
			}
		} else {
			names = append(names, name)
		}
	}
	sort.Strings(names)

	type target struct {
		name        string
		mode        string
		coordinator *quota.Coordinator
		binding     *quotaBinding
	}
	var targets []target
	seen := make(map[*quota.Coordinator]struct{})
	for _, name := range names {
		state := c.next[name]
		if state == nil {
			state = c.runtime.policies[name]
		}
		if state == nil {
			continue
		}
		for _, item := range []struct {
			mode        string
			coordinator *quota.Coordinator
		}{{"enforce", state.enforce}, {"observe", state.observe}} {
			if _, ok := seen[item.coordinator]; ok {
				continue
			}
			seen[item.coordinator] = struct{}{}
			targets = append(targets, target{
				name: name, mode: item.mode, coordinator: item.coordinator,
				binding: c.bindings[name],
			})
		}
	}

	releases := make([]func(), 0, len(targets))
	releaseAll := func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}
	for _, item := range targets {
		releases = append(releases, item.coordinator.PauseAdmissions())
	}
	now := time.Now()
	for _, item := range targets {
		binding := item.binding
		if binding == nil {
			continue
		}
		if err := item.coordinator.CheckReconfigureAt(binding.policy, binding.maxCallers, now); err != nil {
			releaseAll()
			return nil, fmt.Errorf("quota_policies.%s %s state at publication: %w", item.name, item.mode, err)
		}
	}
	c.reclaim = c.refilledOutgoingPolicies(now)
	if err := c.checkPolicyCapacity(); err != nil {
		releaseAll()
		return nil, fmt.Errorf("quota registry at publication: %w", err)
	}
	c.publishAt = now
	var once sync.Once
	return func() { once.Do(releaseAll) }, nil
}

// Commit publishes the candidate while the handler factory's build lock is
// held. The publication guard must check capacity and pause affected admissions
// before live commits; direct quota callers run that preflight here.
func (c *quotaCandidate) Commit() {
	if c == nil || c.done {
		return
	}
	if c.publishAt.IsZero() {
		release, err := c.pauseAndCheck()
		if err != nil {
			panic(fmt.Sprintf("prepared quota publication failed: %v", err))
		}
		defer release()
	}
	if c.runtime.policies == nil {
		c.runtime.policies = make(map[string]*quotaPolicyState)
	}
	for name, state := range c.runtime.policies {
		if _, retained := c.next[name]; retained || !state.active {
			continue
		}
		if _, err := state.enforce.AdvanceAuthorization(); err != nil {
			panic(fmt.Sprintf("prepared removed quota policy fence failed: %v", err))
		}
		if _, err := state.observe.AdvanceAuthorization(); err != nil {
			panic(fmt.Sprintf("prepared removed quota policy fence failed: %v", err))
		}
		for _, scope := range state.scopes {
			scope.fence.Store(false)
		}
		state.scopes = nil
		state.active = false
	}
	for fence := range c.invalidate {
		fence.Store(false)
	}
	for _, name := range c.reclaim {
		delete(c.runtime.policies, name)
	}
	for name, state := range c.next {
		if old := c.runtime.policies[name]; old != nil && c.updates[name] {
			binding := c.bindings[name]
			_, err := old.enforce.ReconfigureWhilePaused(binding.policy, binding.maxCallers, c.changes[name], c.publishAt)
			if err != nil {
				panic(fmt.Sprintf("prepared quota enforcement update failed: %v", err))
			}
			_, err = old.observe.ReconfigureWhilePaused(binding.policy, binding.maxCallers, c.changes[name], c.publishAt)
			if err != nil {
				panic(fmt.Sprintf("prepared quota observation update failed: %v", err))
			}
			if err := old.enforce.ShareOperationCapacityFrom(old.observe); err != nil {
				panic(fmt.Sprintf("prepared quota operation capacity update failed: %v", err))
			}
			state.enforce = old.enforce
			state.observe = old.observe
		}
		state.active = true
		c.runtime.policies[name] = state
		active := state.enforce
		if state.mode == "observe" {
			active = state.observe
		}
		c.bindings[name].version.Store(active.AuthorizationVersion())
		for _, binding := range c.scopeBindings[name] {
			binding.version.Store(active.AuthorizationVersion())
		}
	}
	c.done = true
	c.runtime.mu.Unlock()
}

func (c *quotaCandidate) Abort() {
	if c == nil || c.done {
		return
	}
	c.done = true
	c.runtime.mu.Unlock()
}

func quotaPolicy(cfg config.QuotaPolicyConfig) quota.Policy {
	policy := quota.Policy{
		Application: quota.Limit{Rate: cfg.Rate, Burst: cfg.Burst},
		Classes:     make(map[string]quota.Class, len(cfg.Classes)),
		Operations:  make(map[string]quota.Operation, len(cfg.Operations)),
	}
	for name, class := range cfg.Classes {
		policy.Classes[name] = quota.Class{
			Shared:    quota.Limit{Rate: class.Shared.Rate, Burst: class.Shared.Burst},
			PerCaller: quota.Limit{Rate: class.PerCaller.Rate, Burst: class.PerCaller.Burst},
		}
	}
	for name, operation := range cfg.Operations {
		policy.Operations[name] = quota.Operation{
			Shared:               quota.Limit{Rate: operation.Shared.Rate, Burst: operation.Shared.Burst},
			PerCaller:            quota.Limit{Rate: operation.PerCaller.Rate, Burst: operation.PerCaller.Burst},
			MaxInFlight:          operation.MaxInFlight,
			MaxInFlightPerCaller: operation.MaxInFlightPerCaller,
		}
	}
	return policy
}

func newQuotaBinding(name string, cfg config.QuotaPolicyConfig, policy quota.Policy, state *quotaPolicyState) (*quotaBinding, error) {
	binding := &quotaBinding{
		state:      state,
		mode:       cfg.Mode,
		name:       name,
		maxCallers: cfg.MaxCallers,
		policy:     policy,
		principals: make(map[quotaPrincipalKey]string),
	}
	for className, class := range cfg.Classes {
		for _, principal := range class.Principals {
			key := quotaPrincipalKey{
				method:  principal.Method,
				domain:  principal.Domain,
				issuer:  principal.Issuer,
				subject: principal.Subject,
			}
			binding.principals[key] = className
		}
	}
	for _, pool := range cfg.Pools {
		for _, raw := range pool.CIDRs {
			prefix, err := netip.ParsePrefix(raw)
			if err != nil {
				return nil, err
			}
			if prefix.Addr().Is4In6() {
				if prefix.Bits() < 96 {
					return nil, fmt.Errorf("IPv4-mapped prefix %q is broader than /96", raw)
				}
				prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
			}
			binding.pools = append(binding.pools, quotaPool{prefix: prefix.Masked(), class: pool.Class})
		}
	}
	sort.Slice(binding.pools, func(i, j int) bool {
		if binding.pools[i].prefix.Bits() != binding.pools[j].prefix.Bits() {
			return binding.pools[i].prefix.Bits() > binding.pools[j].prefix.Bits()
		}
		return binding.pools[i].prefix.String() < binding.pools[j].prefix.String()
	})
	return binding, nil
}

type quotaDecisionCounters struct {
	enforce [len(quotaDecisionReasons)]atomic.Uint64
	observe [len(quotaDecisionReasons)]atomic.Uint64
}

var quotaDecisionReasons = [...]string{
	quotaAdmitted,
	string(quota.ReasonApplication),
	string(quota.ReasonClass),
	string(quota.ReasonCaller),
	string(quota.ReasonCallerCapacity),
	string(quota.ReasonOperation),
	string(quota.ReasonOperationCaller),
	string(quota.ReasonOperationCapacity),
	string(quota.ReasonStaleAuthorization),
}

const quotaAdmitted = "admitted"

func (c *quotaDecisionCounters) record(mode, reason string) {
	if c == nil {
		return
	}
	for i, candidate := range quotaDecisionReasons {
		if reason != candidate {
			continue
		}
		switch mode {
		case "enforce":
			c.enforce[i].Add(1)
		case "observe":
			c.observe[i].Add(1)
		}
		return
	}
}

func (r *quotaRuntime) decisionSnapshot() map[string]map[string]float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]map[string]float64, len(r.policies))
	for name, policy := range r.policies {
		if !policy.active {
			continue
		}
		decisions := make(map[string]float64)
		for i, reason := range quotaDecisionReasons {
			if count := policy.decisions.enforce[i].Load(); count > 0 {
				decisions["enforce:"+reason] = float64(count)
			}
			if count := policy.decisions.observe[i].Load(); count > 0 {
				decisions["observe:"+reason] = float64(count)
			}
		}
		if len(decisions) != 0 {
			out[name] = decisions
		}
	}
	return out
}

func (r *quotaRuntime) capacitySnapshot() map[string]map[string]observability.QuotaOperationCapacity {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]map[string]observability.QuotaOperationCapacity)
	for name, policy := range r.policies {
		if !policy.active {
			continue
		}
		operations := policy.enforce.OperationCapacities()
		if len(operations) == 0 {
			continue
		}
		out[name] = make(map[string]observability.QuotaOperationCapacity, len(operations))
		for operation, usage := range operations {
			out[name][operation] = observability.QuotaOperationCapacity{
				Active: usage.Active, Limit: usage.Limit, PerCallerLimit: usage.PerCallerLimit,
			}
		}
	}
	return out
}

type quotaSecurityRoute struct {
	Listen            string
	ServerNames       []string
	RedirectHTTPS     bool
	Withdrawn         bool
	PreflightDecision string
	Match             config.MatchConfig
	Operation         string
	Auth              *config.AuthConfig
	ClientAddress     *config.ClientAddressConfig
	TLS               *config.TLSConfig
	RequireClientCert bool
	BasicDigest       [sha256.Size]byte
	ForwardUpstream   *config.UpstreamConfig
	JWKSUpstream      *config.UpstreamConfig
}

type quotaSecurityPool struct {
	Class string
	CIDRs []string
}

type quotaSecurityPolicy struct {
	Mode        string
	Classes     map[string][]config.QuotaPrincipalMatch
	Pools       map[string]quotaSecurityPool
	Selection   []quotaSecurityServer
	Competitors []quotaSecurityCompetitor
	Fallback    map[string][]string
}

type quotaSecurityCompetitor struct {
	Listen      string
	ServerNames []string
	ScopeBefore int
}

type quotaSecurityServer struct {
	Listen      string
	ServerNames []string
	Default     bool
	Locations   map[string][]quotaSecurityLocation
}

type quotaSecurityLocation struct {
	Match         config.MatchConfig
	Participating bool
	Route         *quotaSecurityRoute
}

func quotaCanonicalServerNames(raw []string) []string {
	names := make([]string, 0, len(raw))
	for _, name := range raw {
		names = append(names, strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), "."))
	}
	sort.Strings(names)
	return slices.Compact(names)
}

func quotaServerScope(server config.ServerConfig) quotaScopeKey {
	var encoded strings.Builder
	for _, name := range quotaCanonicalServerNames(server.ServerNames) {
		encoded.WriteString(strconv.Quote(name))
		encoded.WriteByte(',')
	}
	return quotaScopeKey{listen: server.Listen, names: encoded.String()}
}

func quotaSecurityFingerprintScoped(c *config.Config, policyName string, cfg config.QuotaPolicyConfig, gen *Generation, upstreams map[string]config.UpstreamConfig, scope *quotaScopeKey) ([sha256.Size]byte, error) {
	projection := quotaSecurityPolicy{
		Mode:    cfg.Mode,
		Classes: make(map[string][]config.QuotaPrincipalMatch, len(cfg.Classes)),
		Pools:   make(map[string]quotaSecurityPool, len(cfg.Pools)),
	}
	for name, class := range cfg.Classes {
		projection.Classes[name] = append([]config.QuotaPrincipalMatch(nil), class.Principals...)
		sort.Slice(projection.Classes[name], func(i, j int) bool {
			a, b := projection.Classes[name][i], projection.Classes[name][j]
			return a.Method+"\x00"+a.Domain+"\x00"+a.Issuer+"\x00"+a.Subject <
				b.Method+"\x00"+b.Domain+"\x00"+b.Issuer+"\x00"+b.Subject
		})
	}
	for name, pool := range cfg.Pools {
		canonical := quotaSecurityPool{Class: pool.Class, CIDRs: make([]string, 0, len(pool.CIDRs))}
		for _, raw := range pool.CIDRs {
			prefix, err := netip.ParsePrefix(raw)
			if err != nil {
				return [sha256.Size]byte{}, fmt.Errorf("invalid pool prefix %q: %w", raw, err)
			}
			if prefix.Addr().Is4In6() {
				if prefix.Bits() < 96 {
					return [sha256.Size]byte{}, fmt.Errorf("IPv4-mapped prefix %q is broader than /96", raw)
				}
				prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
			}
			canonical.CIDRs = append(canonical.CIDRs, prefix.Masked().String())
		}
		sort.Strings(canonical.CIDRs)
		projection.Pools[name] = canonical
	}
	if scope == nil {
		raw, err := json.Marshal(projection)
		if err != nil {
			return [sha256.Size]byte{}, err
		}
		return sha256.Sum256(raw), nil
	}
	listens := make(map[string][][]string)
	first := make(map[string]bool)
	defaultParticipates := make(map[string]bool)
	for _, server := range c.Servers {
		isDefault := !first[server.Listen]
		first[server.Listen] = true
		if quotaServerScope(server) != *scope {
			continue
		}
		for _, location := range server.Locations {
			if location.QuotaPolicy == policyName {
				listens[server.Listen] = append(listens[server.Listen], server.ServerNames)
				if isDefault {
					defaultParticipates[server.Listen] = true
				}
				break
			}
		}
	}
	seen := make(map[string]bool)
	fallback := make(map[string]map[string]bool)
	scopeSeen := 0
	for i, server := range c.Servers {
		isDefault := !seen[server.Listen]
		seen[server.Listen] = true
		inScope := quotaServerScope(server) == *scope
		if defaultParticipates[server.Listen] {
			if fallback[server.Listen] == nil {
				fallback[server.Listen] = make(map[string]bool)
			}
			for _, name := range quotaCanonicalServerNames(server.ServerNames) {
				fallback[server.Listen][name] = true
			}
		}
		competes := false
		ties := false
		for _, names := range listens[server.Listen] {
			if router.ServerNamesMayCompete(names, server.ServerNames) {
				competes = true
			}
			if router.ServerNamesMayTie(names, server.ServerNames) {
				ties = true
			}
		}
		if inScope {
			selection := quotaSecurityServer{
				Listen: server.Listen, ServerNames: quotaCanonicalServerNames(server.ServerNames),
				Locations: make(map[string][]quotaSecurityLocation),
			}
			var targets []config.MatchConfig
			for _, location := range server.Locations {
				if location.QuotaPolicy == policyName {
					targets = append(targets, location.Match)
				}
			}
			for j, location := range server.Locations {
				participating := location.QuotaPolicy == policyName
				competes := participating
				for _, target := range targets {
					if router.LocationMayCompete(target, location.Match) {
						competes = true
						break
					}
				}
				if !competes {
					continue
				}
				entry := quotaSecurityLocation{Match: location.Match, Participating: participating}
				if participating {
					if isDefault {
						selection.Default = true
					}
					var basicDigest [sha256.Size]byte
					if raw := gen.basicByLoc[[2]int{i, j}]; len(raw) != 0 {
						basicDigest = sha256.Sum256(raw)
					}
					route := &quotaSecurityRoute{
						Listen:            server.Listen,
						ServerNames:       quotaCanonicalServerNames(server.ServerNames),
						RedirectHTTPS:     server.RedirectHTTPS != 0,
						Withdrawn:         location.Withdrawn,
						PreflightDecision: middleware.CompileCORS(location.CORS).PreflightDecisionKey(),
						Match:             location.Match,
						Operation:         location.QuotaOperation,
						Auth:              location.Auth,
						ClientAddress:     server.ClientAddress,
						TLS:               server.TLS,
						RequireClientCert: location.RequireClientCert,
						BasicDigest:       basicDigest,
					}
					if location.Auth != nil {
						if forward := location.Auth.ForwardAuth; forward != nil {
							up, err := quotaNamedAuthUpstream(forward.URL, upstreams)
							if err != nil {
								return [sha256.Size]byte{}, fmt.Errorf("forward auth authority: %w", err)
							}
							route.ForwardUpstream = up
						}
						if jwt := location.Auth.JWT; jwt != nil {
							up, err := quotaNamedAuthUpstream(jwt.JWKSURL, upstreams)
							if err != nil {
								return [sha256.Size]byte{}, fmt.Errorf("JWKS authority: %w", err)
							}
							route.JWKSUpstream = up
						}
					}
					entry.Route = route
				}
				group := router.LocationDeclarationOrderGroup(location.Match)
				selection.Locations[group] = append(selection.Locations[group], entry)
			}
			projection.Selection = append(projection.Selection, selection)
			scopeSeen++
		} else if competes {
			relativeOrder := -1
			if ties {
				relativeOrder = scopeSeen
			}
			projection.Competitors = append(projection.Competitors, quotaSecurityCompetitor{
				Listen: server.Listen, ServerNames: quotaCanonicalServerNames(server.ServerNames),
				ScopeBefore: relativeOrder,
			})
		}
	}
	sort.Slice(projection.Competitors, func(i, j int) bool {
		a, b := projection.Competitors[i], projection.Competitors[j]
		if a.Listen != b.Listen {
			return a.Listen < b.Listen
		}
		if order := slices.Compare(a.ServerNames, b.ServerNames); order != 0 {
			return order < 0
		}
		return a.ScopeBefore < b.ScopeBefore
	})
	if len(fallback) > 0 {
		projection.Fallback = make(map[string][]string, len(fallback))
		for listen, names := range fallback {
			projection.Fallback[listen] = make([]string, 0, len(names))
			for name := range names {
				projection.Fallback[listen] = append(projection.Fallback[listen], name)
			}
			sort.Strings(projection.Fallback[listen])
		}
	}
	raw, err := json.Marshal(projection)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(raw), nil
}

func quotaNamedAuthUpstream(rawURL string, upstreams map[string]config.UpstreamConfig) (*config.UpstreamConfig, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if up, ok := upstreams[u.Hostname()]; ok {
		return &up, nil
	}
	return nil, nil
}
