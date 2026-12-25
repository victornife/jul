// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build stream

package stream

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strconv"
	"strings"
	"time"

	"jul/internal/streamevidence"
	"jul/internal/upstream"
)

func streamRouteID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "l4-" + hex.EncodeToString(sum[:16])
}

func namedStreamPool(pool *upstream.Pool) string {
	if pool == nil || strings.HasPrefix(pool.Name(), "_stream:") {
		return ""
	}
	return pool.Name()
}

type selectorEvidence struct {
	id, match string
	pool      *upstream.Pool
}

func (r *route) compileSelectorEvidence(key string) {
	sni := make([]string, 0, len(r.sniPools))
	for host := range r.sniPools {
		sni = append(sni, host)
	}
	sort.Strings(sni)
	for _, host := range sni {
		id := streamRouteID(key + "\x00sni\x00" + host)
		r.sniSelectorIDs[host] = id
		r.selectors = append(r.selectors, selectorEvidence{id, "sni=" + strconv.QuoteToASCII(host), r.sniPools[host]})
	}
	seen := make(map[string]bool, len(r.alpnRoutes))
	for i := range r.alpnRoutes {
		rule := &r.alpnRoutes[i]
		offers := make([]string, 0, len(rule.protocols))
		for protocol := range rule.protocols {
			offers = append(offers, strconv.QuoteToASCII(protocol))
		}
		sort.Strings(offers)
		match := "sni=" + strconv.QuoteToASCII(rule.serverName) + " alpn=[" + strings.Join(offers, ", ") + "]"
		rule.id = streamRouteID(key + "\x00alpn\x00" + match)
		// An identical rule later in the list can never be selected.
		if !seen[rule.id] {
			r.selectors = append(r.selectors, selectorEvidence{rule.id, match, rule.pool})
			seen[rule.id] = true
		}
	}
	if len(r.selectors) > 0 && r.defaultPool != nil && r.sniPools["*"] == nil {
		r.defaultID = streamRouteID(key + "\x00default")
		r.selectors = append(r.selectors, selectorEvidence{r.defaultID, "default", r.defaultPool})
	}
}

func (l *listener) evidenceRecord(r *route, pool *upstream.Pool, stage, outcome string) streamevidence.Record {
	return streamevidence.Record{
		Scope:      streamevidence.Scope{Protocol: l.proto, Listen: l.addr, Route: l.id, Pool: namedStreamPool(pool)},
		Activation: r.activation, Stage: stage, Outcome: outcome,
	}
}

const installedEvidenceCap = 64

// ReadEvidence reads the L4 publication, live socket occupancy and retained
// observations together under the L4 owner, not the HTTP pool registry.
func (s *Server) ReadEvidence(scope streamevidence.Scope) streamevidence.Inventory {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := streamevidence.Inventory{Activation: s.activation, Publication: s.publication}
	out.Snapshot = s.evidence.Read(scope, "", time.Now())
	keys := make([]string, 0, len(s.listeners))
	for key := range s.listeners {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		l := s.listeners[key]
		base := streamevidence.Scope{Protocol: l.proto, Listen: l.addr, Route: l.id}
		filter := scope
		filter.Pool, filter.Route = "", ""
		if !filter.Matches(base) {
			continue
		}
		r := l.route.Load()
		add := func(inst streamevidence.Installed) {
			if len(out.Installed) == installedEvidenceCap {
				out.Truncated = true
				return
			}
			out.Installed = append(out.Installed, inst)
		}
		if scope.Matches(base) {
			inst := streamevidence.Installed{Scope: base, OccupancyKnown: true}
			l.udpMu.Lock()
			if l.proto == "tcp" {
				inst.Active = len(l.tcpConns)
			} else {
				inst.Active, inst.Pending, inst.Cap = len(l.udpSessions), len(l.udpPending), r.maxUDPSessions
			}
			l.udpMu.Unlock()
			add(inst)
		}
		addSelector := func(id, match string, pool *upstream.Pool) {
			selector := base
			selector.Route, selector.Pool = id, namedStreamPool(pool)
			selector.ParentRoute = base.Route
			if !scope.Matches(selector) {
				return
			}
			inst := streamevidence.Installed{Scope: selector, Match: match}
			if selector.Pool != "" {
				a := pool.Admission()
				inst.Members, inst.PoolStateKnown = len(pool.Backends()), true
				inst.PoolActive, inst.PoolPending, inst.PoolCap = a.Active(), a.Pending(), a.Policy().MaxActiveRequests()
			}
			add(inst)
		}
		if len(r.selectors) == 0 && namedStreamPool(r.defaultPool) != "" {
			addSelector(base.Route, "named_pool", r.defaultPool)
		}
		for _, selector := range r.selectors {
			addSelector(selector.id, selector.match, selector.pool)
		}
	}
	return out
}

// RelateEvidencePublication carries a completed L4 result across an HTTP-only
// change known not to alter L4. A failed result remains failed.
func (s *Server) RelateEvidencePublication(previous, current uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.publication.AttemptedUnder != previous {
		return
	}
	s.publication.Revision++
	s.publication.AttemptedUnder = current
	if !s.publication.Failed && s.publication.InstalledUnder == previous {
		s.publication.InstalledUnder = current
	}
}

// TryPinEvidencePublication holds the owning L4 publication stable across
// final disclosure without waiting for a listener bind or reload.
func (s *Server) TryPinEvidencePublication(revision uint64) func() {
	if !s.mu.TryRLock() {
		return nil
	}
	if s.publication.Revision != revision {
		s.mu.RUnlock()
		return nil
	}
	return s.mu.RUnlock
}

func (s *Server) fenceRouteDecision(activation uint64, evidence *streamevidence.Handle) {
	if s.decisionEpoch.Load() != 2*activation {
		evidence.Update(func(record *streamevidence.Record) { record.DecisionUncertain = true })
	}
}
