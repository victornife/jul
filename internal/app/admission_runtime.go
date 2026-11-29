// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"jul/internal/config"
	"jul/internal/observability"
	"jul/internal/quota"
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
	maxCallers    int
	attemptPolicy quota.Policy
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
	listeners     map[string]map[string]bool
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

func (r *admissionRuntime) capacitySnapshot() map[string]map[string]observability.AdmissionClassCapacity {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]map[string]observability.AdmissionClassCapacity)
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
			out[name] = classes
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
		listeners:     make(map[string]map[string]bool, len(c.AdmissionPolicies)),
	}
	fail := func(err error) (*admissionCandidate, error) {
		r.mu.Unlock()
		return nil, err
	}

	for name, cfg := range c.AdmissionPolicies {
		attemptPolicy, err := admissionAttemptPolicy(cfg)
		if err != nil {
			return fail(fmt.Errorf("admission_policies.%s: %w", name, err))
		}
		security, listeners, err := admissionSecurityFingerprint(c, name, cfg)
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
		candidate.listeners[name] = listeners
		certificates := make(map[string]string, len(cfg.Certificates))
		for _, match := range cfg.Certificates {
			certificates[match.SHA256] = match.Class
		}
		candidate.bindings[name] = &admissionBinding{name: name, state: state, certificates: certificates}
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

func admissionSecurityFingerprint(c *config.Config, name string, policy config.AdmissionPolicyConfig) ([sha256.Size]byte, map[string]bool, error) {
	type securityInput struct {
		Policy  config.AdmissionPolicyConfig
		Servers []config.ServerConfig
	}
	listeners := make(map[string]bool)
	for _, server := range c.Servers {
		for _, location := range server.Locations {
			if location.AdmissionPolicy == name {
				listeners[server.Listen] = true
				break
			}
		}
	}
	// Preserve server declaration order because route precedence is order
	// sensitive. Include every virtual host sharing an attached listener so an
	// old handler cannot retain protected admission after a routing change.
	var servers []config.ServerConfig
	for _, server := range c.Servers {
		if listeners[server.Listen] {
			servers = append(servers, server)
		}
	}
	input := securityInput{Policy: policy, Servers: servers}
	encoded, err := json.Marshal(input)
	if err != nil {
		return [sha256.Size]byte{}, nil, err
	}
	return sha256.Sum256(encoded), listeners, nil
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

func (c *admissionCandidate) pauseAndCheckClientAuth(changed func(string) bool) (func(), error) {
	if changed != nil {
		for name, listeners := range c.listeners {
			for addr := range listeners {
				if changed(addr) {
					c.updates[name] = true
					c.securityMoves[name] = true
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
		state.mu.Unlock()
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
		state.maxCallers = c.policies[name].MaxCallers
		state.attemptPolicy = c.attempts[name]
		state.security = c.security[name]
		state.active = true
		c.bindings[name].version = state.version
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
	if !state.active || state.version != b.version {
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
	if usage == nil || usage.active >= limits.MaxActive {
		return nil, quota.Decision{}, admissionOverloaded, nil
	}
	key := sha256.Sum256([]byte(caller))
	if limits.MaxActivePerCaller > 0 && usage.callers[key] >= limits.MaxActivePerCaller {
		return nil, quota.Decision{}, admissionOverloaded, nil
	}
	usage.active++
	usage.callers[key]++
	var once sync.Once
	release := func() {
		once.Do(func() {
			state.mu.Lock()
			usage.active--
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
