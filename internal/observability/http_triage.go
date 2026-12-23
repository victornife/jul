// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package observability

import (
	"context"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/upstream"
)

const (
	TriageSampleInterval = 5 * time.Second
	TriageMaxWindow      = time.Minute
	TriageMaxScopes      = 480 // Leaves 32 records for current pool membership.
	triageSamples        = int(TriageMaxWindow/TriageSampleInterval) + 2
	triageShards         = 8
)

type HTTPTriageScope struct {
	Kind, Name, Scheme, Listener string
}

type HTTPTriageCounts struct {
	Requests       uint64
	Errors         uint64
	Affected       uint64
	Outcomes       [middleware.HTTPOutcomeCount]uint64
	LastFailureAt  time.Time
	LastFailure    middleware.HTTPOutcome
	lastFailureSeq uint64
}

type HTTPTriageRow struct {
	Scope  HTTPTriageScope
	Counts HTTPTriageCounts
}

type HTTPTriageWindow struct {
	Start, End   time.Time
	State        string
	Rows         []HTTPTriageRow
	RouteLabels  bool
	InventoryCap bool
}

type httpTriageSnapshot struct {
	at     time.Time
	counts []HTTPTriageCounts
}

type httpTriageShard struct {
	mu      sync.Mutex
	current []HTTPTriageCounts
}

type httpTriage struct {
	generation   uint64
	routeLabels  bool
	inventoryCap bool
	index        map[HTTPTriageScope]int
	scopes       []HTTPTriageScope
	shards       [triageShards]httpTriageShard
	failureSeq   atomic.Uint64
	sampleMu     sync.Mutex
	samples      [triageSamples]httpTriageSnapshot
	next         int
	length       int
}

var httpTriageNode = HTTPTriageScope{Kind: "node"}

// PrepareHTTPTriage builds a fresh inventory; a retired handler cannot
// increment it even when a route ID is reused in the next publication.
func (m *Metrics) PrepareHTTPTriage(generation uint64, servers []config.ServerConfig, pools []upstream.PoolSnapshotKey) func() {
	t := &httpTriage{generation: generation, routeLabels: m.routeLabelEnabled, index: make(map[HTTPTriageScope]int)}
	t.add(httpTriageNode)
	if t.routeLabels {
		t.add(HTTPTriageScope{Kind: "bucket", Name: "_unmatched"})
		t.add(HTTPTriageScope{Kind: "bucket", Name: "_unidentified"})
	}
	for _, srv := range servers {
		t.add(HTTPTriageScope{Kind: "listener", Name: srv.Listen})
	}
	for _, pool := range pools {
		t.add(HTTPTriageScope{Kind: "pool", Name: pool.Name, Scheme: pool.Scheme})
	}
	if t.routeLabels {
		for _, srv := range servers {
			t.add(HTTPTriageScope{Kind: "bucket", Name: "_unmatched", Listener: srv.Listen})
			t.add(HTTPTriageScope{Kind: "bucket", Name: "_unidentified", Listener: srv.Listen})
			for _, route := range srv.Locations {
				if route.RouteID != nil && *route.RouteID != "" {
					t.add(HTTPTriageScope{Kind: "route", Name: *route.RouteID, Listener: srv.Listen})
				}
			}
		}
	}
	for i := range t.shards {
		t.shards[i].current = make([]HTTPTriageCounts, len(t.scopes))
	}
	return func() { m.httpTriage.Store(t) }
}

func (t *httpTriage) add(scope HTTPTriageScope) {
	if _, exists := t.index[scope]; exists {
		return
	}
	if len(t.scopes) == TriageMaxScopes {
		t.inventoryCap = true
		return
	}
	t.index[scope] = len(t.scopes)
	t.scopes = append(t.scopes, scope)
}

func (t *httpTriage) record(listener, route string, o *middleware.HTTPObservation, status int) {
	outcome := o.Outcome(status)
	shard := &t.shards[rand.Uint32()&(triageShards-1)]
	shard.mu.Lock()
	defer shard.mu.Unlock()
	var now time.Time
	var seq uint64
	if outcome != middleware.HTTPOutcomeUnknown {
		now = time.Now()
		seq = t.failureSeq.Add(1)
	}
	shard.current[0].record(outcome, status, now, seq)
	t.inc(shard, HTTPTriageScope{Kind: "listener", Name: listener}, outcome, status, now, seq)
	if o.Pool != "" {
		t.inc(shard, HTTPTriageScope{Kind: "pool", Name: o.Pool, Scheme: o.Scheme}, outcome, status, now, seq)
	}
	if t.routeLabels {
		if strings.HasPrefix(route, "_") {
			t.inc(shard, HTTPTriageScope{Kind: "bucket", Name: route}, outcome, status, now, seq)
			t.inc(shard, HTTPTriageScope{Kind: "bucket", Name: route, Listener: listener}, outcome, status, now, seq)
		} else {
			t.inc(shard, HTTPTriageScope{Kind: "route", Name: route, Listener: listener}, outcome, status, now, seq)
		}
	}
}

func (t *httpTriage) inc(shard *httpTriageShard, scope HTTPTriageScope, outcome middleware.HTTPOutcome, status int, now time.Time, seq uint64) {
	if index, ok := t.index[scope]; ok {
		shard.current[index].record(outcome, status, now, seq)
	}
}

func (c *HTTPTriageCounts) record(outcome middleware.HTTPOutcome, status int, now time.Time, seq uint64) {
	c.Requests++
	serverError := status >= 500 && status < 600
	if serverError {
		c.Errors++
	}
	if serverError || outcome != middleware.HTTPOutcomeUnknown {
		c.Affected++
	}
	if outcome != middleware.HTTPOutcomeUnknown {
		c.Outcomes[outcome]++
		c.LastFailure, c.LastFailureAt, c.lastFailureSeq = outcome, now, seq
	}
}

func (m *Metrics) RunHTTPTriage(ctx context.Context) {
	ticker := time.NewTicker(TriageSampleInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if t := m.httpTriage.Load(); t != nil {
				t.sample(time.Time{})
			}
		}
	}
}

func (t *httpTriage) sample(now time.Time) {
	t.sampleMu.Lock()
	defer t.sampleMu.Unlock()
	sample := &t.samples[t.next]
	if sample.counts == nil {
		sample.counts = make([]HTTPTriageCounts, len(t.scopes))
	}
	// All dimensions of each exchange are counted on one shard. Freeze the
	// shards together so all dimensions share the same sample boundary.
	for i := range t.shards {
		t.shards[i].mu.Lock()
	}
	if now.IsZero() {
		now = time.Now()
	}
	copy(sample.counts, t.shards[0].current)
	t.shards[0].mu.Unlock()
	for i := 1; i < len(t.shards); i++ {
		for j, src := range t.shards[i].current {
			dst := &sample.counts[j]
			dst.Requests += src.Requests
			dst.Errors += src.Errors
			dst.Affected += src.Affected
			for k, count := range src.Outcomes {
				dst.Outcomes[k] += count
			}
			if src.lastFailureSeq > dst.lastFailureSeq {
				dst.LastFailure, dst.LastFailureAt, dst.lastFailureSeq = src.LastFailure, src.LastFailureAt, src.lastFailureSeq
			}
		}
		t.shards[i].mu.Unlock()
	}
	sample.at = now
	t.next = (t.next + 1) % len(t.samples)
	t.length = min(t.length+1, len(t.samples))
}

func (m *Metrics) HTTPTriage(generation uint64, duration time.Duration) HTTPTriageWindow {
	t := m.httpTriage.Load()
	if t == nil {
		return HTTPTriageWindow{State: "unavailable"}
	}
	if t.generation != generation {
		return HTTPTriageWindow{State: "superseded"}
	}
	out := t.window(time.Now(), duration)
	if m.httpTriage.Load() != t {
		return HTTPTriageWindow{State: "superseded"}
	}
	return out
}

func (t *httpTriage) window(now time.Time, duration time.Duration) HTTPTriageWindow {
	out := HTTPTriageWindow{RouteLabels: t.routeLabels, InventoryCap: t.inventoryCap, State: "insufficient_samples"}
	t.sampleMu.Lock()
	defer t.sampleMu.Unlock()
	if t.length < 2 {
		return out
	}
	end := &t.samples[(t.next+len(t.samples)-1)%len(t.samples)]
	if age := now.Sub(end.at); age < 0 || age > 2*TriageSampleInterval {
		out.State = "sample_gap"
		return out
	}
	intervals := int(duration / TriageSampleInterval)
	if duration < TriageSampleInterval || duration > TriageMaxWindow || duration%TriageSampleInterval != 0 {
		return out
	}
	prev := end
	for offset := 2; offset <= min(t.length, intervals+1); offset++ {
		start := &t.samples[(t.next+len(t.samples)-offset)%len(t.samples)]
		if elapsed := prev.at.Sub(start.at); elapsed < TriageSampleInterval/2 || elapsed > 3*TriageSampleInterval/2 {
			out.State = "sample_gap"
			return out
		}
		if offset == intervals+1 {
			if elapsed := end.at.Sub(start.at); elapsed < duration-TriageSampleInterval/2 || elapsed > duration+TriageSampleInterval/2 {
				out.State = "sample_gap"
				return out
			}
			return triageDelta(out, t.scopes, *start, *end)
		}
		prev = start
	}
	return out
}

func triageDelta(out HTTPTriageWindow, scopes []HTTPTriageScope, start, end httpTriageSnapshot) HTTPTriageWindow {
	rows := make([]HTTPTriageRow, len(scopes))
	for i, scope := range scopes {
		a, b := start.counts[i], end.counts[i]
		if b.Requests < a.Requests || b.Errors < a.Errors || b.Affected < a.Affected {
			out.State = "reset"
			return out
		}
		for j, before := range a.Outcomes {
			if b.Outcomes[j] < before {
				out.State = "reset"
				return out
			}
			b.Outcomes[j] -= before
		}
		b.Requests -= a.Requests
		b.Errors -= a.Errors
		b.Affected -= a.Affected
		// The snapshots establish the boundary even when an observation and
		// the opening sample received the same clock tick.
		if b.lastFailureSeq <= a.lastFailureSeq {
			b.LastFailure, b.LastFailureAt, b.lastFailureSeq = middleware.HTTPOutcomeUnknown, time.Time{}, 0
		}
		rows[i] = HTTPTriageRow{Scope: scope, Counts: b}
	}
	out.Start, out.End, out.State, out.Rows = start.at, end.at, "sampled", rows
	return out
}
