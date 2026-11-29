// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"jul/internal/config"
	"jul/internal/observability"
	"jul/internal/quota"
	"jul/internal/router"
)

const maxAdmissionPolicyStates = 9

type admissionRuntime struct {
	mu       sync.Mutex
	policies map[string]*admissionPolicyState
}

type admissionPolicyState struct {
	gate          sync.RWMutex
	mu            sync.Mutex
	attempts      *quota.Coordinator
	security      [sha256.Size]byte
	version       uint64
	active        bool
	classLimits   map[string]config.AdmissionClassConfig
	classUsage    map[string]*admissionClassUsage
	activeSlots   int
	maxActive     int
	maxCallers    int
	attemptPolicy quota.Policy
	scopes        map[admissionScopeKey]*quotaScopeState
	decisions     [admissionDecisionCount]atomic.Uint64
}

type admissionClassUsage struct {
	active  int
	callers map[[sha256.Size]byte]int
}

type admissionBinding struct {
	name         string
	state        *admissionPolicyState
	version      uint64
	certificates map[string]string
	scope        *atomic.Bool
}

type admissionScopeKey struct {
	quotaScopeKey
	match string
}

type admissionCandidate struct {
	runtime       *admissionRuntime
	next          map[string]*admissionPolicyState
	bindings      map[string]*admissionBinding
	policies      map[string]config.AdmissionPolicyConfig
	attempts      map[string]quota.Policy
	security      map[string][sha256.Size]byte
	updates       map[string]bool
	securityMoves map[string]bool
	scopes        map[string]map[admissionScopeKey]*quotaScopeState
	scopeBindings map[string]map[admissionScopeKey]*admissionBinding
	serverScopes  map[int]admissionScopeKey
	routeScopes   map[[2]int]admissionScopeKey
	invalidate    map[*atomic.Bool]bool
	reclaim       []string
	publishAt     time.Time
	done          bool
}

type admissionResult uint8

const (
	admissionAllowed admissionResult = iota
	admissionRateLimited
	admissionOverloaded
	admissionStale
)

const admissionDecisionCount = 5

var admissionDecisionNames = [admissionDecisionCount]string{
	"admitted", "attempt_limited", "overloaded", "stale", "internal_error",
}

func newAdmissionRuntime() *admissionRuntime {
	return &admissionRuntime{policies: make(map[string]*admissionPolicyState)}
}

func (r *admissionRuntime) decisionSnapshot() map[string]map[string]float64 {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]map[string]float64)
	for name, state := range r.policies {
		state.mu.Lock()
		if state.active {
			counts := make(map[string]float64, admissionDecisionCount)
			for i, label := range admissionDecisionNames {
				counts[label] = float64(state.decisions[i].Load())
			}
			out[name] = counts
		}
		state.mu.Unlock()
	}
	return out
}

func (r *admissionRuntime) capacitySnapshot() map[string]observability.AdmissionPolicyCapacity {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]observability.AdmissionPolicyCapacity)
	for name, state := range r.policies {
		state.mu.Lock()
		if state.active {
			classes := make(map[string]observability.AdmissionClassCapacity, len(state.classLimits))
			for class, limits := range state.classLimits {
				usage := state.classUsage[class]
				active := 0
				if usage != nil {
					active = usage.active
				}
				classes[class] = observability.AdmissionClassCapacity{
					Active:         active,
					Limit:          limits.MaxActive,
					PerCallerLimit: limits.MaxActivePerCaller,
				}
			}
			draining := make(map[string]int)
			for class, usage := range state.classUsage {
				if _, exists := state.classLimits[class]; !exists && usage.active > 0 {
					draining[class] = usage.active
				}
			}
			out[name] = observability.AdmissionPolicyCapacity{
				Active: state.activeSlots, Limit: state.maxActive, DrainingClasses: draining, Classes: classes,
			}
		}
		state.mu.Unlock()
	}
	return out
}

func (r *admissionRuntime) prepare(c *config.Config, gen *Generation) (*admissionCandidate, error) {
	if r == nil && len(c.AdmissionPolicies) == 0 {
		return nil, nil
	}
	if r == nil {
		return nil, fmt.Errorf("admission policies are configured but the process admission runtime is unavailable")
	}
	r.mu.Lock()
	if len(c.AdmissionPolicies) == 0 && len(r.policies) == 0 {
		r.mu.Unlock()
		return nil, nil
	}
	candidate := &admissionCandidate{
		runtime:       r,
		next:          make(map[string]*admissionPolicyState, len(c.AdmissionPolicies)),
		bindings:      make(map[string]*admissionBinding, len(c.AdmissionPolicies)),
		policies:      make(map[string]config.AdmissionPolicyConfig, len(c.AdmissionPolicies)),
		attempts:      make(map[string]quota.Policy, len(c.AdmissionPolicies)),
		security:      make(map[string][sha256.Size]byte, len(c.AdmissionPolicies)),
		updates:       make(map[string]bool, len(c.AdmissionPolicies)),
		securityMoves: make(map[string]bool, len(c.AdmissionPolicies)),
		scopes:        make(map[string]map[admissionScopeKey]*quotaScopeState, len(c.AdmissionPolicies)),
		scopeBindings: make(map[string]map[admissionScopeKey]*admissionBinding, len(c.AdmissionPolicies)),
		serverScopes:  make(map[int]admissionScopeKey, len(c.Servers)),
		routeScopes:   make(map[[2]int]admissionScopeKey),
		invalidate:    make(map[*atomic.Bool]bool),
	}
	fail := func(err error) (*admissionCandidate, error) {
		r.mu.Unlock()
		return nil, err
	}
	var routing map[string]*admissionListenerIndex
	if len(c.AdmissionPolicies) != 0 {
		var err error
		routing, err = indexAdmissionRouting(c.Servers)
		if err != nil {
			return fail(err)
		}
	}

	for name, cfg := range c.AdmissionPolicies {
		attemptPolicy, err := admissionAttemptPolicy(cfg)
		if err != nil {
			return fail(fmt.Errorf("admission_policies.%s: %w", name, err))
		}
		security, err := admissionSecurityFingerprint(cfg)
		if err != nil {
			return fail(fmt.Errorf("admission_policies.%s security fingerprint: %w", name, err))
		}
		current := r.policies[name]
		changed := false
		attemptsChanged := current == nil
		active := false
		if current != nil {
			current.mu.Lock()
			changed = current.security != security
			attemptsChanged = current.attemptPolicy.Application != attemptPolicy.Application ||
				!sameAdmissionQuotaClasses(current.attemptPolicy.Classes, attemptPolicy.Classes) ||
				current.maxCallers != cfg.MaxCallers
			active = current.active
			version := current.version
			current.mu.Unlock()
			if version == ^uint64(0) && (changed || !active) {
				return fail(fmt.Errorf("admission_policies.%s authorization version exhausted", name))
			}
		}

		var state *admissionPolicyState
		if current == nil {
			attempts, err := quota.NewCoordinator(attemptPolicy, cfg.MaxCallers)
			if err != nil {
				return fail(fmt.Errorf("admission_policies.%s attempt state: %w", name, err))
			}
			state = &admissionPolicyState{
				attempts:      attempts,
				version:       1,
				classLimits:   admissionClassLimits(cfg),
				classUsage:    make(map[string]*admissionClassUsage, len(cfg.Classes)),
				maxCallers:    cfg.MaxCallers,
				attemptPolicy: attemptPolicy,
			}
			for class := range cfg.Classes {
				state.classUsage[class] = &admissionClassUsage{callers: make(map[[sha256.Size]byte]int)}
			}
			attemptsChanged = false
		} else {
			if attemptsChanged {
				if err := current.attempts.CheckReconfigure(attemptPolicy, cfg.MaxCallers); err != nil {
					return fail(fmt.Errorf("admission_policies.%s attempt state: %w", name, err))
				}
			}
			state = current
		}

		candidate.next[name] = state
		candidate.policies[name] = cfg
		candidate.attempts[name] = attemptPolicy
		candidate.security[name] = security
		candidate.updates[name] = changed || attemptsChanged || !active
		candidate.securityMoves[name] = changed
		certificates := make(map[string]string, len(cfg.Certificates))
		for _, match := range cfg.Certificates {
			certificates[match.SHA256] = match.Class
		}
		candidate.bindings[name] = &admissionBinding{name: name, state: state, certificates: certificates}
		candidate.scopes[name] = make(map[admissionScopeKey]*quotaScopeState)
		candidate.scopeBindings[name] = make(map[admissionScopeKey]*admissionBinding)
		for i, server := range c.Servers {
			listener := routing[server.Listen]
			indexed := listener.byIndex[i]
			for j, location := range server.Locations {
				if location.AdmissionPolicy != name {
					continue
				}
				key := admissionScopeKey{quotaScopeKey: indexed.scope, match: indexed.routes[j].key}
				candidate.routeScopes[[2]int{i, j}] = key
				if _, exists := candidate.serverScopes[i]; !exists {
					candidate.serverScopes[i] = key
				}
				if candidate.scopes[name][key] != nil {
					continue
				}
				fingerprint, err := listener.scopeFingerprint(name, key, location.Match)
				if err != nil {
					return fail(fmt.Errorf("admission_policies.%s routing scope fingerprint: %w", name, err))
				}
				var scope *quotaScopeState
				if current != nil && active {
					scope = current.scopes[key]
				}
				if scope == nil || scope.security != fingerprint {
					fence := &atomic.Bool{}
					fence.Store(true)
					scope = &quotaScopeState{security: fingerprint, fence: fence}
				}
				candidate.scopes[name][key] = scope
				binding := &admissionBinding{name: name, state: state, certificates: certificates, scope: scope.fence}
				candidate.scopeBindings[name][key] = binding
				if candidate.bindings[name].scope == nil {
					candidate.bindings[name] = binding
				}
			}
		}
		if current != nil {
			for key, old := range current.scopes {
				if candidate.scopes[name][key] != old {
					candidate.invalidate[old.fence] = true
					candidate.updates[name] = true
				}
			}
		}
	}
	for name, state := range r.policies {
		if _, retained := candidate.next[name]; retained {
			continue
		}
		state.mu.Lock()
		if state.active && state.version == ^uint64(0) {
			state.mu.Unlock()
			return fail(fmt.Errorf("removed admission policy %q authorization version exhausted", name))
		}
		candidate.updates[name] = state.active
		candidate.securityMoves[name] = state.active
		state.mu.Unlock()
	}

	candidate.reclaim = candidate.refilledOutgoing(time.Time{})
	if err := candidate.checkCapacity(); err != nil {
		return fail(err)
	}
	return candidate, nil
}

func admissionAttemptPolicy(cfg config.AdmissionPolicyConfig) (quota.Policy, error) {
	policy := quota.Policy{Classes: make(map[string]quota.Class, len(cfg.Classes))}
	for name, class := range cfg.Classes {
		caller := class.Attempts
		if class.PerCallerAttempts != nil {
			caller = *class.PerCallerAttempts
		}
		policy.Classes[name] = quota.Class{
			Shared:    quota.Limit{Rate: class.Attempts.Rate, Burst: class.Attempts.Burst},
			PerCaller: quota.Limit{Rate: caller.Rate, Burst: caller.Burst},
		}
		if class.Attempts.Rate > quotaMaxRate-policy.Application.Rate ||
			class.Attempts.Burst > quotaMaxRate-policy.Application.Burst {
			return quota.Policy{}, fmt.Errorf("shared attempt allocations exceed the %d request/second and burst ceiling", quotaMaxRate)
		}
		policy.Application.Rate += class.Attempts.Rate
		policy.Application.Burst += class.Attempts.Burst
	}
	return policy, nil
}

const quotaMaxRate = 1_000_000_000

func sameAdmissionQuotaClasses(a, b map[string]quota.Class) bool {
	if len(a) != len(b) {
		return false
	}
	for name, left := range a {
		if right, ok := b[name]; !ok || left != right {
			return false
		}
	}
	return true
}

func admissionClassLimits(cfg config.AdmissionPolicyConfig) map[string]config.AdmissionClassConfig {
	limits := make(map[string]config.AdmissionClassConfig, len(cfg.Classes))
	for name, class := range cfg.Classes {
		limits[name] = class
	}
	return limits
}

func admissionSecurityFingerprint(policy config.AdmissionPolicyConfig) ([sha256.Size]byte, error) {
	encoded, err := json.Marshal(policy)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(encoded), nil
}

type admissionIndexedRoute struct {
	location *config.LocationConfig
	key      string
	match    json.RawMessage
	group    string
}

type admissionRegexSelection struct {
	// Order distinguishes a selected route from identical competing matchers.
	Order    int
	Location *config.LocationConfig
}

type admissionServerIndex struct {
	scope         quotaScopeKey
	config        config.ServerConfig
	names         []string
	forward       string
	routes        []admissionIndexedRoute
	exact         map[string][]*admissionIndexedRoute
	literals      []*admissionIndexedRoute
	attached      map[string]map[string]bool
	regexMatchers [sha256.Size]byte
	regexSelected map[string]map[string][]admissionRegexSelection
}

type admissionListenerIndex struct {
	servers  []*admissionServerIndex
	byIndex  map[int]*admissionServerIndex
	fallback []string
	trust    []string
	tls      bool
	required bool
}

func indexAdmissionRouting(servers []config.ServerConfig) (map[string]*admissionListenerIndex, error) {
	listeners := make(map[string]*admissionListenerIndex)
	for i, server := range servers {
		listener := listeners[server.Listen]
		if listener == nil {
			listener = &admissionListenerIndex{
				byIndex:  make(map[int]*admissionServerIndex),
				required: listenerClientAuthRequired(servers, server.Listen),
			}
			listeners[server.Listen] = listener
		}
		indexed := &admissionServerIndex{
			scope: quotaServerScope(server), config: server, names: server.ServerNames,
			forward: listenerClientCertForward(servers, server.Listen, server),
			routes:  make([]admissionIndexedRoute, len(server.Locations)),
			exact:   make(map[string][]*admissionIndexedRoute), attached: make(map[string]map[string]bool),
		}
		indexed.config.Locations = nil
		indexed.config.ServerNames = quotaCanonicalServerNames(server.ServerNames)
		listener.fallback = append(listener.fallback, indexed.config.ServerNames...)
		if server.TLS != nil && server.TLS.Enabled {
			listener.tls = true
			if server.TLS.ClientAuth != nil {
				raw, err := json.Marshal(server.TLS.ClientAuth)
				if err != nil {
					return nil, fmt.Errorf("servers[%d] admission client trust: %w", i, err)
				}
				listener.trust = append(listener.trust, string(raw))
			}
		}
		// All regex targets share these matcher groups; only selected actions differ.
		regexMatchers := make(map[string][]json.RawMessage)
		regexOrder := 0
		for j := range server.Locations {
			location := &server.Locations[j]
			match, err := json.Marshal(location.Match)
			if err != nil {
				return nil, fmt.Errorf("servers[%d].locations[%d] admission route matcher: %w", i, j, err)
			}
			route := &indexed.routes[j]
			*route = admissionIndexedRoute{location: location, key: string(match), match: match,
				group: router.LocationDeclarationOrderGroup(location.Match)}
			if router.LocationMayCompete(config.MatchConfig{Type: "regex"}, location.Match) {
				regexMatchers[route.group] = append(regexMatchers[route.group], route.match)
			}
			if location.Match.Type == "regex" {
				if name := location.AdmissionPolicy; name != "" {
					if indexed.regexSelected == nil {
						indexed.regexSelected = make(map[string]map[string][]admissionRegexSelection)
					}
					if indexed.regexSelected[name] == nil {
						indexed.regexSelected[name] = make(map[string][]admissionRegexSelection)
					}
					indexed.regexSelected[name][route.key] = append(indexed.regexSelected[name][route.key],
						admissionRegexSelection{Order: regexOrder, Location: location})
				}
				regexOrder++
			}
			switch location.Match.Type {
			case "exact":
				indexed.exact[location.Match.Path] = append(indexed.exact[location.Match.Path], route)
				fallthrough
			default:
				indexed.literals = append(indexed.literals, route)
			case "regex":
			}
			if name := location.AdmissionPolicy; name != "" {
				if indexed.attached[name] == nil {
					indexed.attached[name] = make(map[string]bool)
				}
				indexed.attached[name][route.key] = true
			}
		}
		raw, err := json.Marshal(regexMatchers)
		if err != nil {
			return nil, fmt.Errorf("servers[%d] admission regex competitors: %w", i, err)
		}
		indexed.regexMatchers = sha256.Sum256(raw)
		sort.SliceStable(indexed.literals, func(i, j int) bool {
			return indexed.literals[i].location.Match.Path < indexed.literals[j].location.Match.Path
		})
		listener.servers = append(listener.servers, indexed)
		listener.byIndex[i] = indexed
	}
	for _, listener := range listeners {
		sort.Strings(listener.fallback)
		sort.Strings(listener.trust)
		listener.fallback = slices.Compact(listener.fallback)
		listener.trust = slices.Compact(listener.trust)
	}
	return listeners, nil
}

// Exact matches only compete with the same exact path. Non-root prefixes use
// the contiguous range of literal descendants; regexes and root can overlap
// across groups. Order within a declaration-order group is preserved.
func (s *admissionServerIndex) competingRoutes(target config.MatchConfig) iter.Seq[*admissionIndexedRoute] {
	return func(yield func(*admissionIndexedRoute) bool) {
		switch {
		case target.Type == "exact":
			for _, route := range s.exact[target.Path] {
				if !yield(route) {
					return
				}
			}
		case target.Type == "regex" || target.Path == "/":
			for i := range s.routes {
				route := &s.routes[i]
				if router.LocationMayCompete(target, route.location.Match) && !yield(route) {
					return
				}
			}
		default:
			start := sort.Search(len(s.literals), func(i int) bool {
				return s.literals[i].location.Match.Path >= target.Path
			})
			for _, route := range s.literals[start:] {
				if !strings.HasPrefix(route.location.Match.Path, target.Path) || !yield(route) {
					return
				}
			}
		}
	}
}

// Scope follows host and location routing precedence and listener-wide trust.
func (l *admissionListenerIndex) scopeFingerprint(name string, scope admissionScopeKey, target config.MatchConfig) ([sha256.Size]byte, error) {
	type competitor struct {
		Names       []string
		ScopeBefore int
	}
	type route struct {
		Match    json.RawMessage
		Selected *config.LocationConfig
	}
	type selection struct {
		Server        config.ServerConfig
		Locations     map[string][]route
		RegexMatchers *[sha256.Size]byte
		RegexSelected []admissionRegexSelection
		Default       bool
		Forward       string
	}
	input := struct {
		Selection   []selection
		Competitors []competitor
		Fallback    []string
		TLS         bool
		Required    bool
		Trust       []string
	}{TLS: l.tls, Required: l.required, Trust: l.trust}
	var targets [][]string
	for i, server := range l.servers {
		if server.scope == scope.quotaScopeKey && server.attached[name][scope.match] {
			targets = append(targets, server.names)
			if i == 0 {
				input.Fallback = l.fallback
			}
		}
	}
	scopeSeen := 0
	for i, server := range l.servers {
		if server.scope == scope.quotaScopeKey {
			locations := make(map[string][]route)
			selection := selection{Server: server.config, Locations: locations, Default: i == 0, Forward: server.forward}
			if target.Type == "regex" {
				selection.RegexMatchers = &server.regexMatchers
				selection.RegexSelected = server.regexSelected[name][scope.match]
			} else {
				for indexed := range server.competingRoutes(target) {
					entry := route{Match: indexed.match}
					if indexed.location.AdmissionPolicy == name && indexed.key == scope.match {
						entry.Selected = indexed.location
					}
					locations[indexed.group] = append(locations[indexed.group], entry)
				}
			}
			input.Selection = append(input.Selection, selection)
			scopeSeen++
			continue
		}
		competes, ties := false, false
		for _, target := range targets {
			competes = competes || router.ServerNamesMayCompete(target, server.names)
			ties = ties || router.ServerNamesMayTie(target, server.names)
		}
		if competes {
			order := -1
			if ties {
				order = scopeSeen
			}
			input.Competitors = append(input.Competitors, competitor{server.config.ServerNames, order})
		}
	}
	sort.Slice(input.Competitors, func(i, j int) bool {
		a, _ := json.Marshal(input.Competitors[i])
		b, _ := json.Marshal(input.Competitors[j])
		return string(a) < string(b)
	})
	raw, err := json.Marshal(input)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(raw), nil
}

func (c *admissionCandidate) refilledOutgoing(at time.Time) []string {
	var reclaim []string
	for name, state := range c.runtime.policies {
		if _, retained := c.next[name]; retained {
			continue
		}
		full, _ := state.attempts.RefillStatusAt(at)
		if full && !state.hasActive() {
			reclaim = append(reclaim, name)
		}
	}
	sort.Strings(reclaim)
	return reclaim
}

func (s *admissionPolicyState) hasActive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, usage := range s.classUsage {
		if usage.active != 0 {
			return true
		}
	}
	return false
}

func (c *admissionCandidate) checkCapacity() error {
	additions := 0
	for name := range c.next {
		if c.runtime.policies[name] == nil {
			additions++
		}
	}
	if len(c.runtime.policies)-len(c.reclaim)+additions <= maxAdmissionPolicyStates {
		return nil
	}
	for _, name := range sortedAdmissionPolicyNames(c.runtime.policies) {
		if _, retained := c.next[name]; retained {
			continue
		}
		if containsAdmissionName(c.reclaim, name) {
			continue
		}
		_, wait := c.runtime.policies[name].attempts.RefillStatus()
		return fmt.Errorf("admission policy registry is bounded at %d remembered policies; retired policy %q is still depleted or has active slots (estimated refill in %s)", maxAdmissionPolicyStates, name, wait.Round(time.Millisecond))
	}
	return fmt.Errorf("admission policy registry is bounded at %d remembered policies; cannot reserve %d additional identities", maxAdmissionPolicyStates, additions)
}

func sortedAdmissionPolicyNames[T any](items map[string]T) []string {
	names := make([]string, 0, len(items))
	for name := range items {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func containsAdmissionName(names []string, name string) bool {
	for _, candidate := range names {
		if candidate == name {
			return true
		}
	}
	return false
}

func (c *admissionCandidate) Binding(name string) *admissionBinding {
	if c == nil {
		return nil
	}
	return c.bindings[name]
}

func (c *admissionCandidate) BindingForServer(name string, serverIndex int) *admissionBinding {
	if c == nil {
		return nil
	}
	return c.scopeBindings[name][c.serverScopes[serverIndex]]
}

func (c *admissionCandidate) BindingForRoute(name string, serverIndex, locationIndex int) *admissionBinding {
	if c == nil {
		return nil
	}
	return c.scopeBindings[name][c.routeScopes[[2]int{serverIndex, locationIndex}]]
}

func (c *admissionCandidate) pauseAndCheckClientAuth(changed func(string) bool) (func(), error) {
	if changed != nil {
		for name, scopes := range c.scopes {
			old := c.runtime.policies[name]
			if old == nil {
				continue
			}
			for key, scope := range scopes {
				if changed(key.listen) {
					if prior := old.scopes[key]; prior != nil && prior == scope {
						fence := &atomic.Bool{}
						fence.Store(true)
						scopes[key] = &quotaScopeState{security: scope.security, fence: fence}
						c.scopeBindings[name][key].scope = fence
						c.invalidate[prior.fence] = true
					}
					c.updates[name] = true
				}
			}
		}
	}
	names := sortedAdmissionPolicyNames(c.runtime.policies)
	for name := range c.next {
		if _, exists := c.runtime.policies[name]; !exists {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var releases []func()
	releaseAll := func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}
	seen := make(map[*admissionPolicyState]bool)
	for _, name := range names {
		state := c.next[name]
		if state == nil {
			state = c.runtime.policies[name]
		}
		if state == nil || !c.updates[name] || seen[state] {
			continue
		}
		state.gate.Lock()
		releases = append(releases, state.gate.Unlock)
		seen[state] = true
		releases = append(releases, state.attempts.PauseAdmissions())
	}
	unlock := releaseAll
	now := time.Now()
	for name, state := range c.next {
		if !c.updates[name] || state.attempts == nil {
			continue
		}
		if err := state.attempts.CheckReconfigureAt(c.attempts[name], c.policies[name].MaxCallers, now); err != nil {
			unlock()
			return nil, fmt.Errorf("admission_policies.%s attempt state at publication: %w", name, err)
		}
	}
	c.reclaim = c.refilledOutgoing(now)
	if err := c.checkCapacity(); err != nil {
		unlock()
		return nil, fmt.Errorf("admission registry at publication: %w", err)
	}
	c.publishAt = now
	var once sync.Once
	return func() { once.Do(unlock) }, nil
}

func (c *admissionCandidate) Commit() {
	if c == nil || c.done {
		return
	}
	if c.publishAt.IsZero() {
		release, err := c.pauseAndCheckClientAuth(nil)
		if err != nil {
			panic(fmt.Sprintf("prepared admission publication failed: %v", err))
		}
		defer release()
	}
	for name, state := range c.runtime.policies {
		if _, retained := c.next[name]; retained {
			continue
		}
		state.mu.Lock()
		if state.active {
			state.active = false
			state.version++
		}
		for _, scope := range state.scopes {
			scope.fence.Store(false)
		}
		state.scopes = nil
		state.mu.Unlock()
	}
	for fence := range c.invalidate {
		fence.Store(false)
	}
	for _, name := range c.reclaim {
		delete(c.runtime.policies, name)
	}
	for name, state := range c.next {
		if old := c.runtime.policies[name]; old != nil && c.updates[name] {
			_, err := old.attempts.ReconfigureWhilePaused(
				c.attempts[name], c.policies[name].MaxCallers, c.securityMoves[name], c.publishAt,
			)
			if err != nil {
				panic(fmt.Sprintf("prepared admission attempt update failed: %v", err))
			}
		}
		state.mu.Lock()
		if c.securityMoves[name] {
			state.version++
		}
		for class, usage := range state.classUsage {
			if _, retained := c.policies[name].Classes[class]; !retained && usage.active == 0 {
				delete(state.classUsage, class)
			}
		}
		for class := range c.policies[name].Classes {
			if state.classUsage[class] == nil {
				state.classUsage[class] = &admissionClassUsage{callers: make(map[[sha256.Size]byte]int)}
			}
		}
		state.classLimits = admissionClassLimits(c.policies[name])
		state.maxActive = 0
		for _, class := range state.classLimits {
			state.maxActive += class.MaxActive
		}
		state.maxCallers = c.policies[name].MaxCallers
		state.attemptPolicy = c.attempts[name]
		state.security = c.security[name]
		state.scopes = c.scopes[name]
		state.active = true
		c.bindings[name].version = state.version
		for _, binding := range c.scopeBindings[name] {
			binding.version = state.version
		}
		state.mu.Unlock()
		c.runtime.policies[name] = state
	}
	c.done = true
	c.runtime.mu.Unlock()
}

func (c *admissionCandidate) Abort() {
	if c == nil || c.done {
		return
	}
	c.done = true
	c.runtime.mu.Unlock()
}

func (b *admissionBinding) admit(class, caller string) (func(), quota.Decision, admissionResult, error) {
	state := b.state
	state.gate.RLock()
	defer state.gate.RUnlock()
	state.mu.Lock()
	defer state.mu.Unlock()
	if !state.active || state.version != b.version || (b.scope != nil && !b.scope.Load()) {
		return nil, quota.Decision{}, admissionStale, nil
	}
	decision, err := state.attempts.Admit(class, caller)
	if err != nil {
		return nil, quota.Decision{}, admissionOverloaded, err
	}
	if !decision.Allowed {
		if decision.Reason == quota.ReasonCallerCapacity {
			return nil, decision, admissionOverloaded, nil
		}
		return nil, decision, admissionRateLimited, nil
	}
	limits, ok := state.classLimits[class]
	if !ok {
		return nil, quota.Decision{}, admissionStale, nil
	}
	usage := state.classUsage[class]
	if usage == nil || usage.active >= limits.MaxActive || state.activeSlots >= state.maxActive {
		return nil, quota.Decision{}, admissionOverloaded, nil
	}
	key := sha256.Sum256([]byte(caller))
	if limits.MaxActivePerCaller > 0 && usage.callers[key] >= limits.MaxActivePerCaller {
		return nil, quota.Decision{}, admissionOverloaded, nil
	}
	usage.active++
	state.activeSlots++
	usage.callers[key]++
	var once sync.Once
	release := func() {
		once.Do(func() {
			state.mu.Lock()
			usage.active--
			state.activeSlots--
			if usage.callers[key] <= 1 {
				delete(usage.callers, key)
			} else {
				usage.callers[key]--
			}
			if state.classLimits[class].MaxActive == 0 && usage.active == 0 {
				delete(state.classUsage, class)
			}
			state.mu.Unlock()
		})
	}
	return release, decision, admissionAllowed, nil
}

func (s *admissionPolicyState) recordDecision(result admissionResult, err error) string {
	index := admissionInternalError
	if err == nil {
		switch result {
		case admissionAllowed:
			index = admissionAdmitted
		case admissionRateLimited:
			index = admissionAttemptLimited
		case admissionOverloaded:
			index = admissionOverloadedCount
		case admissionStale:
			index = admissionStaleCount
		}
	}
	s.decisions[index].Add(1)
	return admissionDecisionNames[index]
}

const (
	admissionAdmitted = iota
	admissionAttemptLimited
	admissionOverloadedCount
	admissionStaleCount
	admissionInternalError
)

func admissionClassForCertificate(binding *admissionBinding, fingerprint [sha256.Size]byte) string {
	return binding.certificates[admissionCertificateKey(fingerprint)]
}

func admissionCertificateKey(fingerprint [sha256.Size]byte) string {
	return hex.EncodeToString(fingerprint[:])
}

func admissionRetryAfter(w http.ResponseWriter, delay time.Duration) {
	if delay <= 0 {
		return
	}
	seconds := int((delay + time.Second - 1) / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
}
