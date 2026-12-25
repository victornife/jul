// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

// Package streamevidence retains bounded process-local evidence from the native
// gRPC and L4 data planes. It does not retain payloads or client identifiers.
package streamevidence

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	Capacity            = 256
	Window              = time.Minute
	GRPCReferenceHeader = "Jul-Stream-Reference"
)

type Scope struct {
	Protocol, Listen, Route, Pool, Scheme string
	ParentRoute                           string // Listener aggregate for an exact L4 TCP selector.
}

func (s Scope) matches(other Scope) bool {
	return (s.Protocol == "" || s.Protocol == other.Protocol) &&
		(s.Listen == "" || s.Listen == other.Listen) &&
		(s.Route == "" || s.Route == other.Route || s.Route == other.ParentRoute) &&
		(s.Pool == "" || s.Pool == other.Pool) &&
		(s.Scheme == "" || s.Scheme == other.Scheme)
}

func (s Scope) Matches(other Scope) bool { return s.matches(other) }

type Installed struct {
	Scope
	Match                            string
	Withdrawn                        bool
	Active, Pending, Cap             int
	OccupancyKnown                   bool
	Members                          int
	PoolActive, PoolPending, PoolCap int64
	PoolStateKnown                   bool
}

type Inventory struct {
	Activation  uint64
	Publication Publication
	Installed   []Installed
	Truncated   bool
	Snapshot
}

// Publication fences an L4 owner snapshot against the HTTP publication that
// requested it. An unsuccessful attempt does not advance InstalledUnder.
type Publication struct {
	Revision, AttemptedUnder, InstalledUnder uint64
	Failed                                   bool
}

type Record struct {
	Scope
	Activation, Generation     uint64
	Reference                  string
	Started, Ended             time.Time
	Stage, Outcome, Reason     string
	Selection, Backend         string
	Status                     string
	TimeoutAdvertised          bool
	DialAttempts, DialFailures uint64
	DecisionUncertain          bool
	LastDialFailure            string
	Dispatched, Headers        bool
	InputEOF                   bool
	Up, Down, Reused           uint64
}

type Snapshot struct {
	Records           []Record
	ActiveOmitted     int
	RecentFull        bool
	RecentOverwritten bool // A terminal record still in the readable window was evicted.
	ReferenceLocal    bool
}

type Store struct {
	mu            sync.Mutex
	active        map[*Handle]struct{}
	omitted       int
	recent        [Capacity]Record
	next          int
	full          bool
	latestEvicted time.Time
	key           [32]byte
	prefix        string
	serial        uint64
}

type Handle struct {
	store            *Store
	mu               sync.Mutex
	record           Record // guarded by mu
	skipped          bool
	finished         atomic.Bool
	up, down, reused atomic.Uint64
	inputEOF         atomic.Bool
}

func New() *Store {
	s := &Store{active: make(map[*Handle]struct{})}
	_, _ = rand.Read(s.key[:])
	s.prefix = "gs_" + hex.EncodeToString(s.key[:8]) + "_"
	return s
}

func (s *Store) Start(r Record, exact bool) *Handle {
	if s == nil {
		return nil
	}
	r.Started = time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.active) == Capacity {
		s.omitted++
		return &Handle{store: s, record: r, skipped: true}
	}
	if exact {
		s.serial++
		r.Reference = s.prefix + strconv.FormatUint(s.serial, 16)
	}
	h := &Handle{store: s, record: r}
	s.active[h] = struct{}{}
	return h
}

func (h *Handle) Reference() string {
	if h == nil {
		return ""
	}
	return h.record.Reference // immutable after Start
}

func (h *Handle) Retained() bool { return h != nil && !h.skipped }

func (h *Handle) Update(update func(*Record)) {
	if h == nil {
		return
	}
	h.mu.Lock()
	if !h.finished.Load() {
		update(&h.record)
	}
	h.mu.Unlock()
}

// Backend labels a selected member without disclosing its address. The stable
// label is scoped to this boot/store, including across reloads.
func (h *Handle) Backend(identity string) string {
	if h == nil || h.skipped {
		return ""
	}
	mac := hmac.New(sha256.New, h.store.key[:])
	_, _ = mac.Write([]byte(identity))
	sum := mac.Sum(nil)
	return "member:" + hex.EncodeToString(sum[:12])
}

func (h *Handle) Progress(up bool, n uint64) {
	if h == nil {
		return
	}
	if up {
		h.up.Add(n)
	} else {
		h.down.Add(n)
	}
}

func (h *Handle) InputEnded() {
	if h != nil {
		h.inputEOF.Store(true)
	}
}

func (h *Handle) Reuse() {
	if h != nil {
		h.reused.Add(1)
	}
}

func (h *Handle) copy() Record {
	r := h.record
	r.Up, r.Down, r.Reused, r.InputEOF = h.up.Load(), h.down.Load(), h.reused.Load(), h.inputEOF.Load()
	return r
}

func (h *Handle) Finish(stage, outcome, reason string) {
	if h == nil || !h.finished.CompareAndSwap(false, true) {
		return
	}
	s := h.store
	s.mu.Lock()
	defer s.mu.Unlock()
	if h.skipped {
		s.omitted--
	} else {
		delete(s.active, h)
	}
	h.mu.Lock()
	r := h.copy()
	h.mu.Unlock()
	r.Ended = time.Now()
	if stage != "" {
		r.Stage = stage
	}
	if outcome != "" {
		r.Outcome, r.Reason = outcome, reason
	}
	if r.Outcome == "" {
		r.Outcome = "terminal_unknown"
	}
	s.append(r)
}

// Note records a decision that did not allocate an active unit (e.g. a
// dropped new datagram at the UDP admission cap).
func (s *Store) Note(r Record) {
	if s == nil {
		return
	}
	r.Started = time.Now()
	r.Ended = r.Started
	s.mu.Lock()
	s.append(r)
	s.mu.Unlock()
}

func (s *Store) append(r Record) {
	if evicted := s.recent[s.next].Ended; evicted.After(s.latestEvicted) {
		s.latestEvicted = evicted
	}
	s.recent[s.next] = r
	s.next = (s.next + 1) % Capacity
	if s.next == 0 {
		s.full = true
	}
}

func (s *Store) Read(scope Scope, ref string, now time.Time) Snapshot {
	var out Snapshot
	if s == nil {
		return out
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out.ActiveOmitted, out.RecentFull = s.omitted, s.full
	start := now.Add(-Window)
	out.RecentOverwritten = !s.latestEvicted.IsZero() && !s.latestEvicted.Before(start)
	out.ReferenceLocal = ref == "" || len(ref) >= len(s.prefix) && ref[:len(s.prefix)] == s.prefix
	if !out.ReferenceLocal {
		return out
	}
	match := func(r Record) bool { return (ref == "" || r.Reference == ref) && scope.matches(r.Scope) }
	for h := range s.active {
		h.mu.Lock()
		if match(h.record) {
			out.Records = append(out.Records, h.copy())
		}
		h.mu.Unlock()
	}
	for _, r := range s.recent {
		if !r.Ended.IsZero() && !r.Ended.Before(start) && match(r) {
			out.Records = append(out.Records, r)
		}
	}
	return out
}

type sourceKey struct{}

type Source struct {
	Store                  *Store
	Listen                 string
	Generation, Activation uint64
	PoolGeneration         *atomic.Uint64
}

// FenceDecision is sampled around native admission and selection. The handler
// can stay pinned after a registry commit changes a reused pool.
func (s Source) FenceDecision(handle *Handle) {
	if s.PoolGeneration != nil && s.PoolGeneration.Load() != s.Generation {
		handle.Update(func(r *Record) { r.DecisionUncertain = true })
	}
}

func WithSource(ctx context.Context, source Source) context.Context {
	return context.WithValue(ctx, sourceKey{}, source)
}

func SourceFrom(ctx context.Context) Source {
	source, _ := ctx.Value(sourceKey{}).(Source)
	return source
}
