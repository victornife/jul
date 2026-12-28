// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package cache

import (
	"context"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"jul/internal/background"
	"jul/internal/config"
	"jul/internal/logthrottle"
	"jul/internal/middleware"
	"jul/internal/respwriter"
	"jul/internal/tracing"
	"jul/internal/versionid"
)

// Cache is a two-tier HTTP response cache. The memory tier overflows evicted
// entries to the disk tier (when configured).
//
// Entries published to either tier are immutable; see Entry. Cache instances
// outlive handler generations: the composition root creates one Cache per
// process and every reload wraps the new handler tree with it, so cached data
// survives an ordinary configuration reload.
type Cache struct {
	inspectKey [32]byte
	samples    atomic.Pointer[decisionBuffer]
	mem        *memStore
	disk       *diskStore

	// policy is the atomically-swappable scalar snapshot (#92): default TTL,
	// stale-while-revalidate, stale-if-error, and the per-entry capture limit.
	// Every request-path read loads exactly one snapshot via Policy() so a
	// single cache decision never mixes values from two configurations.
	policy atomic.Pointer[CachePolicy]
	// diskEvictionFailures counts disk files a capacity reduction failed to
	// remove (#92); see DiskEvictionFailures.
	diskEvictionFailures atomic.Int64

	log *slog.Logger

	reMu  sync.Mutex
	calls map[revalidateKey]*revalidateCall // in-flight revalidations

	fillMu     sync.Mutex
	fills      map[string]*fillCall // in-flight cold-miss fills (#525)
	onFillLock func(outcome string)
	onRange    func(outcome string)

	// varyMu serializes the read-modify-write of a base resource's variant
	// membership stub. Publishing a variant and recording it in the stub must be
	// one step, or two concurrent variant writes lose one another's membership
	// and leave an entry that invalidation can no longer reach.
	varyMu sync.Mutex

	// genMu, genSeq, keyGen, and purgeGen assign monotonic per-key generations
	// across the memory and disk tiers so a slow disk lookup cannot resurrect a
	// deleted/replaced entry into memory and a slow write-through cannot
	// overwrite a newer disk entry. Entries in keyGen are reference-counted by
	// in-flight operations and tier residency (inMem/inDisk), and are reclaimed
	// in O(1) time once a key is idle and absent from both tiers.
	genMu                     sync.Mutex
	genSeq                    atomic.Uint64
	keyGen                    map[string]*keyGenState
	purgeGen                  uint64
	byHost                    map[string]map[string]struct{}
	byResourceID              map[string][2]string
	baseVariants              map[string]map[string]struct{}
	tagIndex                  map[string]map[string]map[string]struct{}
	baseIndexedTags           map[string][]string
	totalTagLinks             int
	fences                    []selectorFence
	fenceFloorGen             uint64
	hostFenceFloorGen         map[string]uint64
	incompleteFloorGen        uint64
	incompleteHostFloorGen    map[string]uint64
	evictedIncompleteHostGens map[string]map[uint64]struct{}
	latestFenceGen            atomic.Uint64
	incompleteFenceGen        atomic.Uint64
	incompleteFenceHost       atomic.Pointer[string]
	startupHighWaterGen       atomic.Uint64
	reconciledFenceGens       map[uint64]bool
	versions                  atomic.Pointer[versionid.Context]
	originOpSeq               uint64
	inflightOps               map[uint64]uint64
	routePolicyDigest         map[string][16]byte
	routeMatchers             map[string]string
	routeBackends             map[string]string
	routeReloadPolicies       map[string]string
	routeMatcherGen           map[string]uint64
	routePolicyCommitted      bool
	inCandidateBuild          bool
	pendingRouteHandlers      []pendingRouteHandler
	routeCommitMu             sync.Mutex
	routePolicyFloor          map[string]uint64
	routeEpoch                map[string]uint64
	routeConfigs              map[string]RouteCacheConfig
	routeStateSnap            atomic.Pointer[routeStateSnapshot]
	globalPolicyFloorGen      uint64
	onBeforeReclaim           func(key string)
	onAfterFenceInstall       func(sel NormalizedSelector, fenceGen uint64)
	onAfterDiskPublication    func(key string, gen uint64)

	// observe, when set, receives one bounded outcome per revalidation
	// decision. It is installed by the composition root so the cache does not
	// depend on the observability package.
	observe func(outcome string)

	// capture bounds the bytes all in-flight captures hold at once (#505);
	// onCaptureSkip, when set, receives one bounded reason per response that
	// was streamed without being captured.
	capture       captureBudget
	onCaptureSkip func(reason string)
	onTagSkip     func(reason string)
	onInvalidate  func(selector, outcome string, memRemoved, diskRemoved int)
	// captureSkipLog bounds the debug line: the sizes and concurrency that
	// trigger a skip are chosen by clients and origins.
	captureSkipLog logthrottle.Limiter

	// now is the clock seam. Production leaves it nil and reads time.Now;
	// tests install a deterministic clock so freshness, Age and stale-window
	// assertions never depend on wall-clock timing.
	now func() time.Time
}

func (c *Cache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// The X-Cache result values. The set is closed and small on purpose: it is
// reported in a response header AND used as the `state` label of
// jul_cache_events_total, so an unbounded or request-derived value would be a
// cardinality defect. Every value describes what actually happened to THIS
// request, not what the cache would like to have done.
const (
	// stateHit means the response came from a fresh stored entry.
	stateHit = "HIT"
	// stateMiss means the response came from the origin.
	stateMiss = "MISS"
	// stateStale means a stored entry was served past its freshness lifetime,
	// under stale-while-revalidate or stale-if-error.
	stateStale = "STALE"
	// stateRevalidated means the origin confirmed the stored entry during this
	// request and the confirmed copy was served.
	stateRevalidated = "REVALIDATED"
	// stateBypass means the cache was not consulted at all.
	stateBypass = "BYPASS"
)

// cacheableStatus lists response codes safe to cache by default.
var cacheableStatus = map[int]bool{
	http.StatusOK:                   true,
	http.StatusNonAuthoritativeInfo: true,
	http.StatusMovedPermanently:     true,
	http.StatusNotFound:             true,
	http.StatusGone:                 true,
}

// New builds a Cache from config. It returns (nil, nil) when caching is
// disabled so callers can treat a nil *Cache as "no caching". The logger (may be
// nil) receives operational warnings from the disk tier, such as foreign files
// found in the cache directory or a failed disk write.
func New(cfg config.CacheConfig, logger *slog.Logger) (*Cache, error) {
	return NewWithVersionContext(cfg, logger, nil)
}

// NewWithVersionContext builds a Cache and binds the node's confidential
// effective-version context before running startup incomplete-purge recovery (#666).
func NewWithVersionContext(cfg config.CacheConfig, logger *slog.Logger, versions *versionid.Context) (*Cache, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	if logger == nil {
		logger = slog.Default()
	}
	c := &Cache{
		log:    logger,
		calls:  make(map[revalidateKey]*revalidateCall),
		fills:  make(map[string]*fillCall),
		keyGen: make(map[string]*keyGenState),
	}
	if versions != nil {
		c.versions.Store(versions)
	}
	pol := policyFromConfig(cfg)
	if err := c.initInspection(); err != nil {
		return nil, err
	}
	c.setDecisionSampling(pol.DecisionSamples)
	c.policy.Store(&pol)
	c.mem = newMemStore(cfg.MemoryMaxSize.Bytes(), nil)
	c.mem.pinVictims = func(victims []*memItem) {
		c.genMu.Lock()
		c.pinVictimsLocked(victims)
		c.genMu.Unlock()
	}
	c.mem.onEvictItem = func(it *memItem) {
		c.recordKeyDecision(it.key, "memory_eviction", decisionOrigin{})
		if c.disk != nil && !c.disk.hasKey(it.key) && c.isGenCurrent(it.key, it.gen) && !c.isPublicationFenced(it.gen, it.key, it.entry, nil) {
			c.writeThroughObserved(it.key, it.entry, it.gen, it.gen, true, nil)
		}
		if it.pinnedState != nil {
			c.finishKeyOp(it.pinnedState)
		}
	}
	if cfg.DiskPath != "" {
		d, err := newDiskStore(cfg.DiskPath, cfg.DiskMaxSize.Bytes(), logger)
		if err != nil {
			return nil, err
		}
		// Recover before attaching callbacks: corrupt metadata cleanup can call
		// back into genMu, and must finish before taking the item snapshot.
		c.routeEpoch, c.routeMatchers, c.routeBackends, c.routeReloadPolicies = d.loadRouteEpochState()
		intents := d.loadPurgeIntents()
		d.onEviction = func(k string) { c.recordKeyDecision(k, "disk_eviction", decisionOrigin{}) }
		d.onSkip = c.captureSkipped
		d.checkGen = c.isGenCurrent
		d.canCommit = c.canCommitToDisk
		d.onKeyDiskState = c.setKeyDiskState
		d.onRehydrate = c.onDiskRehydrated
		c.disk = d
		d.mu.Lock()
		rehydrated := d.snapshotItemsLocked()
		d.mu.Unlock()
		c.onDiskRehydrated(rehydrated)
		if hw := d.highWaterMark(); hw > c.genSeq.Load() {
			c.genSeq.Store(hw)
		}
		c.startupHighWaterGen.Store(c.genSeq.Load())
		if len(intents) > 0 {
			c.reconcileRecoveredPurgeIntents(intents)
		}
	}
	return c, nil
}

// SetVersionContext binds the node's confidential effective-version context
// for keyed recovery target verifiers (#666).
func (c *Cache) SetVersionContext(v *versionid.Context) {
	if c == nil {
		return
	}
	c.versions.Store(v)
}

func (c *Cache) versionContext() *versionid.Context {
	if c != nil {
		if v := c.versions.Load(); v != nil {
			return v
		}
	}
	return versionid.Process()
}

// WasPurgeFenceReconciledOnStartup reports whether fenceGen was reconciled by
// startup incomplete-purge recovery (#666).
func (c *Cache) WasPurgeFenceReconciledOnStartup(fenceGen uint64) bool {
	if c == nil || fenceGen == 0 {
		return false
	}
	c.genMu.Lock()
	defer c.genMu.Unlock()
	return c.reconciledFenceGens[fenceGen]
}

// SetRevalidationObserver installs a bounded counter for background
// revalidation outcomes. The values passed to fn are the package's own outcome
// constants — never a cache key, URL, host, or error string — so they are safe
// as a metric label. Call it once at startup, before the cache serves traffic.
func (c *Cache) SetRevalidationObserver(fn func(outcome string)) {
	if c == nil {
		return
	}
	c.observe = fn
}

func (c *Cache) observeRevalidation(outcome revalidateOutcome) {
	if c.observe != nil {
		c.observe(string(outcome))
	}
}

// SetCaptureSkipObserver installs a bounded counter for responses streamed
// without being captured for storage. fn receives only the package's reason
// constants ("oversize", "budget"). Call it once at startup, before the cache
// serves traffic.
func (c *Cache) SetCaptureSkipObserver(fn func(reason string)) {
	if c == nil {
		return
	}
	c.onCaptureSkip = fn
}

// SetTagSkipObserver installs a bounded counter for responses whose origin tag
// metadata was invalid, oversize, or exceeded the tag index limit (#621).
func (c *Cache) SetTagSkipObserver(fn func(reason string)) {
	if c == nil {
		return
	}
	c.onTagSkip = fn
}

func (c *Cache) tagSkipped(reason string) {
	if c != nil && c.onTagSkip != nil && reason != "" {
		c.onTagSkip(reason)
	}
}

// SetInvalidationObserver installs a bounded counter for cache invalidation
// operations and per-tier removed entries (#621).
func (c *Cache) SetInvalidationObserver(fn func(selector, outcome string, memRemoved, diskRemoved int)) {
	if c == nil {
		return
	}
	c.onInvalidate = fn
}

// newCaptureAccount binds one capture to the cache-wide in-flight budget.
func (c *Cache) newCaptureAccount() captureAccount {
	return captureAccount{budget: &c.capture, onSkip: c.captureSkipped}
}

func (c *Cache) captureSkipped(reason string) {
	if c.onCaptureSkip != nil {
		c.onCaptureSkip(reason)
	}
	if c.captureSkipLog.Allow(diskWriteFailureLogInterval) {
		c.log.Debug("cache: response streamed without capture; not stored",
			"reason", reason, "limit_bytes", c.Policy().MaxEntryBytes,
			"inflight_capture_bytes", c.capture.inflight.Load())
	}
}

type keyGenState struct {
	key                    string
	baseKey                string
	resourceID             string
	host                   string
	requestURI             string
	method                 string
	isVariant              bool
	isVaryStub             bool
	variants               []string
	tags                   []string
	retainedTags           []string
	ingestedTagHeaders     [8]string
	ingestedTagHeaderCount int
	bodyBytes              int64
	memBytes               int64
	diskBytes              int64
	createdAt              time.Time
	evidence               *publicationEvidence
	expiresAt              time.Time
	staleUntil             time.Time
	varyFields             []string
	routeScope             string
	gen                    uint64
	inflight               int32
	inMem                  bool
	inDisk                 bool
	indexed                bool
}

func (c *Cache) beginNextGenLocked(key string) (st *keyGenState, gen, prevGen uint64, hadPrev bool) {
	if c.keyGen == nil {
		c.keyGen = make(map[string]*keyGenState)
	}
	g := c.genSeq.Add(1)
	if existing, ok := c.keyGen[key]; ok {
		prevGen = existing.gen
		existing.gen = g
		existing.inflight++
		return existing, g, prevGen, true
	}
	st = &keyGenState{key: key, gen: g, inflight: 1}
	c.keyGen[key] = st
	return st, g, 0, false
}

func (c *Cache) beginReadGenLocked(key string) (st *keyGenState, preGen, prePurge uint64) {
	if c.keyGen == nil {
		c.keyGen = make(map[string]*keyGenState)
	}
	existing, ok := c.keyGen[key]
	if !ok {
		existing = &keyGenState{key: key}
		c.keyGen[key] = existing
	}
	existing.inflight++
	return existing, existing.gen, c.purgeGen
}

func (c *Cache) maybeReclaimLocked(st *keyGenState) {
	if st == nil {
		return
	}
	if cur, ok := c.keyGen[st.key]; ok && cur == st && st.inflight == 0 {
		st.inMem = c.mem != nil && c.mem.hasKey(st.key)
		if !st.inMem && !st.inDisk {
			c.unindexKeyEntryLocked(st)
			delete(c.keyGen, st.key)
		}
	}
}

func (c *Cache) finishKeyOp(st *keyGenState) {
	if st == nil {
		return
	}
	hook := c.onBeforeReclaim
	c.genMu.Lock()
	st.inflight--
	if st.inflight < 0 {
		st.inflight = 0
	}
	if hook == nil {
		c.maybeReclaimLocked(st)
		c.genMu.Unlock()
		return
	}
	c.genMu.Unlock()
	hook(st.key)
	c.genMu.Lock()
	c.maybeReclaimLocked(st)
	c.genMu.Unlock()
}

func (c *Cache) setKeyDiskState(key string, inDisk bool) {
	c.genMu.Lock()
	if st, ok := c.keyGen[key]; ok {
		st.inDisk = inDisk
		if !inDisk {
			c.maybeReclaimLocked(st)
		}
	}
	c.genMu.Unlock()
}

func (c *Cache) pinVictimsLocked(victims []*memItem) {
	for _, it := range victims {
		if st, ok := c.keyGen[it.key]; ok {
			if st.gen == it.gen && (c.mem == nil || !c.mem.hasKey(it.key)) {
				st.inMem = false
			}
			st.inflight++
			it.pinnedState = st
		}
	}
}

func (c *Cache) isGenCurrentLocked(key string, gen uint64) bool {
	if gen < c.purgeGen {
		return false
	}
	if st, ok := c.keyGen[key]; ok && st.gen != 0 {
		return st.gen == gen
	}
	return gen == 0 && c.purgeGen == 0
}

func (c *Cache) isGenCurrent(key string, gen uint64) bool {
	c.genMu.Lock()
	defer c.genMu.Unlock()
	return c.isGenCurrentLocked(key, gen)
}

func (c *Cache) canCommitToDisk(key string, gen, startGen uint64, hasStartGen bool, e *Entry, extraTags []string) bool {
	c.genMu.Lock()
	defer c.genMu.Unlock()
	if !c.isGenCurrentLocked(key, gen) {
		return false
	}
	if e != nil && !e.IsVaryStub && e.tagPolicyTracked {
		if curPol := c.Policy(); curPol.TagHeaderCount > 0 && (e.ingestedTagHeaderCount != curPol.TagHeaderCount || e.ingestedTagHeaders != curPol.TagHeaders) {
			return false
		}
	}
	if hasStartGen && e != nil && (c.isPublicationFencedLocked(startGen, key, e.Tags, extraTags) || c.isPolicyPublicationFencedLocked(startGen, e)) {
		return false
	}
	return true
}

func (c *Cache) hasStoredKey(key string) bool {
	if _, ok := c.mem.get(key); ok {
		return true
	}
	if c.disk != nil {
		return c.disk.hasKey(key)
	}
	return false
}

func (c *Cache) mayMatchIncompleteFenceHost(key string) bool {
	hp := c.incompleteFenceHost.Load()
	if hp == nil || *hp == "" {
		return true
	}
	nl1 := strings.IndexByte(key, '\n')
	if nl1 < 0 {
		return true
	}
	rest := key[nl1+1:]
	nl2 := strings.IndexByte(rest, '\n')
	if nl2 < 0 {
		return true
	}
	return rest[:nl2] == *hp
}

func (c *Cache) get(key string) (*Entry, bool) {
	if e, mgen, ok := c.mem.getWithGen(key); ok {
		if lf := c.incompleteFenceGen.Load(); lf > 0 && mgen <= lf && c.mayMatchIncompleteFenceHost(key) && c.isResidentEntryFenced(mgen, key, e) {
			c.delOneIfGenAtMost(key, mgen)
		} else {
			return e, true
		}
	}
	if c.disk != nil {
		c.genMu.Lock()
		st, preGen, prePurge := c.beginReadGenLocked(key)
		c.genMu.Unlock()
		memCap := c.Policy().MemoryCapBytes()
		e, diskGen, ok := c.disk.getWithMemCapObserved(key, memCap, func() { c.recordKeyDecision(key, "disk_read_failed", decisionOrigin{}) })
		if !ok {
			c.finishKeyOp(st)
			return nil, false
		}
		c.genMu.Lock()
		curSt := c.keyGen[key]
		curGen := uint64(0)
		if curSt != nil {
			curGen = curSt.gen
		}
		tagPolicyOK := true
		if !e.IsVaryStub {
			if curPol := c.Policy(); curPol.TagHeaderCount > 0 {
				if !e.tagPolicyTracked || e.ingestedTagHeaderCount != curPol.TagHeaderCount || e.ingestedTagHeaders != curPol.TagHeaders {
					tagPolicyOK = false
				}
			}
		}
		stillValid := c.purgeGen == prePurge && curSt == st && curGen == preGen &&
			tagPolicyOK && c.isGenCurrentLocked(key, diskGen) && !c.isResidentEntryFencedLocked(diskGen, key, e.Tags)
		if !stillValid {
			c.genMu.Unlock()
			if !tagPolicyOK {
				c.delOneIfGenAtMost(key, diskGen)
			}
			c.finishKeyOp(st)
			return c.mem.get(key)
		}
		var victims []*memItem
		if e.diskBody == nil {
			victims = c.mem.putWithGen(key, e, diskGen) // promote memory-eligible entry under genMu
			st.inMem = c.mem.hasKey(key)
			if st.inMem {
				st.memBytes = e.Size() + int64(len(key))
			}
			c.pinVictimsLocked(victims)
		}
		c.genMu.Unlock()
		c.mem.flushVictims(victims)
		c.finishKeyOp(st)
		return e, true
	}
	return nil, false
}

func (c *Cache) set(key string, e *Entry) {
	c.setWithResult(key, e)
}

func (c *Cache) setWithResult(key string, e *Entry) bool {
	return c.setWithStartGen(key, e, 0, false)
}

func (c *Cache) setIfNotFenced(key string, e *Entry, startGen uint64, extraTags []string) (fenced bool) {
	_, fenced, _ = c.setCoreWithStartGen(key, e, startGen, true, extraTags)
	return fenced
}

func (c *Cache) setWithStartGen(key string, e *Entry, startGen uint64, hasStartGen bool) bool {
	stored, _, _ := c.setCoreWithStartGen(key, e, startGen, hasStartGen, nil)
	return stored
}

func (c *Cache) setCoreWithStartGen(key string, e *Entry, startGen uint64, hasStartGen bool, extraTags []string) (stored, fenced bool, publishedGen uint64) {
	c.genMu.Lock()
	if e != nil && !e.IsVaryStub {
		curPol := c.Policy()
		if e.tagPolicyTracked {
			if curPol.TagHeaderCount > 0 && (e.ingestedTagHeaderCount != curPol.TagHeaderCount || e.ingestedTagHeaders != curPol.TagHeaders) {
				c.genMu.Unlock()
				return false, true, 0
			}
		} else {
			e.ingestedTagHeaderCount = curPol.TagHeaderCount
			e.ingestedTagHeaders = curPol.TagHeaders
			e.tagPolicyTracked = true
		}
	}
	if hasStartGen && e != nil && (c.isPublicationFencedLocked(startGen, key, e.Tags, extraTags) || c.isPolicyPublicationFencedLocked(startGen, e)) {
		c.genMu.Unlock()
		return false, true, 0
	}
	if e != nil && len(e.Tags) > 0 {
		if _, host, _, _, ok := parseBaseKeyParts(key); ok {
			if !c.canReserveTagLinksLocked(host, baseKeyOf(key), e.Tags) {
				c.genMu.Unlock()
				c.recordKeyDecision(key, "tag_capture_rejected", decisionOrigin{})
				c.tagSkipped(TagSkipIndexLimit)
				return false, true, 0
			}
		}
	}
	st, gen, prevGen, hadPrev := c.beginNextGenLocked(key)
	var victims []*memItem
	if e != nil && e.diskBody != nil {
		c.mem.del(key)
		st.inMem = false
		st.memBytes = 0
	} else {
		victims = c.mem.putWithGen(key, e, gen)
		st.inMem = c.mem.hasKey(key)
		if st.inMem && e != nil {
			st.memBytes = e.Size() + int64(len(key))
		} else {
			st.memBytes = 0
		}
		c.pinVictimsLocked(victims)
	}
	if e != nil {
		c.indexKeyEntryLocked(st, e)
	}
	c.genMu.Unlock()
	c.mem.flushVictims(victims)
	if c.disk != nil {
		if !c.writeThroughObserved(key, e, gen, startGen, hasStartGen, extraTags) {
			if e != nil && e.diskBody != nil {
				c.genMu.Lock()
				if c.keyGen[key] == st && st.gen == gen {
					if hadPrev {
						st.gen = prevGen
					} else {
						st.gen = 0
					}
				}
				fencedAfterDisk := hasStartGen && (c.isPublicationFencedLocked(startGen, key, e.Tags, extraTags) || c.isPolicyPublicationFencedLocked(startGen, e))
				c.genMu.Unlock()
				if fencedAfterDisk {
					c.delOneIfGenAtMost(key, gen)
				}
				c.finishKeyOp(st)
				return false, fencedAfterDisk, 0
			}
			// Memory write-through failed, while memory now holds the new generation `gen`.
			// Remove or tombstone any older disk generation (< gen) for `key` so a
			// subsequent restart cannot rehydrate and serve the superseded disk value.
			c.disk.delIfOlderGen(key, gen)
		} else if e != nil {
			c.genMu.Lock()
			st.diskBytes = e.BodyLen()
			c.genMu.Unlock()
		}
	}
	if hasStartGen && e != nil {
		c.genMu.Lock()
		fencedAfter := c.isPublicationFencedLocked(startGen, key, e.Tags, extraTags) || c.isPolicyPublicationFencedLocked(startGen, e)
		c.genMu.Unlock()
		if fencedAfter {
			c.delOneIfGenAtMost(key, gen)
			c.finishKeyOp(st)
			return false, true, 0
		}
	}
	c.finishKeyOp(st)
	return c.hasStoredKey(key), false, gen
}

// Delete removes a single key from both tiers. When the key holds a Vary stub,
// every variant the stub owns is removed with it: deleting the stub alone would
// strand the hashed variant entries in the store, where a later stub with the
// same Vary could make them reachable again.
func (c *Cache) Delete(key string) {
	_, _ = c.DeleteResult(key)
}

// DeleteResult removes a single key (and any owned Vary variants) from both
// tiers and returns the structured durability outcome (#668).
func (c *Cache) DeleteResult(key string) (InvalidateResult, error) {
	started := time.Now().UTC()
	if c != nil {
		started = c.clock().UTC()
	}
	sel := NormalizedSelector{Kind: SelectorKey, Key: key}
	if c == nil {
		return InvalidateResult{
			Selector:              sel,
			State:                 "succeeded",
			Outcome:               "cache_disabled",
			InvalidationEffective: "effective",
			StartedAt:             started,
			CompletedAt:           started,
		}, nil
	}
	memRem, diskRem, retired, failed, uncertain := c.deleteAtMostGenWithResult(key, math.MaxUint64)
	reps := 0
	if memRem > 0 || diskRem > 0 {
		reps = 1
	}
	res := InvalidateResult{
		Selector:                   sel,
		InvalidatedResources:       reps,
		InvalidatedRepresentations: reps,
		MemoryEntriesRemoved:       memRem,
		DiskEntriesRemoved:         diskRem,
		ActiveReadersRetired:       retired,
		FailedEntries:              failed,
		StartedAt:                  started,
		CompletedAt:                c.clock().UTC(),
	}
	finalizeInvalidateOutcome(&res, uncertain, false)
	return res, nil
}

func (c *Cache) deleteAtMostGen(key string, maxGen uint64) {
	_, _, _, _, _ = c.deleteAtMostGenWithResult(key, maxGen)
}

func (c *Cache) deleteAtMostGenWithResult(key string, maxGen uint64) (memRem, diskRem, retired, failed int, uncertain bool) {
	c.varyMu.Lock()
	defer c.varyMu.Unlock()
	var extraVars []string
	c.genMu.Lock()
	if st := c.keyGen[key]; st != nil && st.gen <= maxGen {
		extraVars = append(extraVars, st.variants...)
		if c.baseVariants != nil {
			for vk := range c.baseVariants[key] {
				extraVars = append(extraVars, vk)
			}
		}
	}
	c.genMu.Unlock()
	if maxGen == math.MaxUint64 {
		if e, ok := c.get(key); ok && e.IsVaryStub {
			extraVars = append(extraVars, e.Variants...)
		}
	}
	allKeys := make([]string, 0, len(extraVars)+1)
	seen := make(map[string]struct{}, len(extraVars)+1)
	for _, vk := range extraVars {
		if _, ok := seen[vk]; ok {
			continue
		}
		seen[vk] = struct{}{}
		allKeys = append(allKeys, vk)
	}
	if _, ok := seen[key]; !ok {
		allKeys = append(allKeys, key)
	}
	// When a disk tier is configured, execute a crash-consistent tombstone batch
	// across all owned variants and the base key BEFORE dropping in-memory state
	// so an interrupted sensitive-Vary or 304 retirement cannot resurrect an
	// older disk entry across restart (#666).
	if c.disk != nil && len(allKeys) > 0 {
		diskRem, retired, failed, uncertain = c.disk.deleteBatchAtMostGen(allKeys, maxGen)
	}
	for _, k := range allKeys {
		m, d, r, f, u := c.delOneIfGenAtMostWithResult(k, maxGen, c.disk != nil && len(allKeys) > 0)
		memRem += m
		diskRem += d
		retired += r
		failed += f
		if u {
			uncertain = true
		}
	}
	return memRem, diskRem, retired, failed, uncertain
}

func (c *Cache) delOne(key string) {
	c.delOneIfGenAtMost(key, math.MaxUint64)
}

func (c *Cache) delOneIfGenAtMost(key string, maxGen uint64) {
	_, _, _, _, _ = c.delOneIfGenAtMostWithResult(key, maxGen, false)
}

func (c *Cache) delOneIfGenAtMostWithResult(key string, maxGen uint64, diskAlreadyBatched bool) (memRem, diskRem, retired, failed int, uncertain bool) {
	c.genMu.Lock()
	if maxGen != math.MaxUint64 {
		if existing, ok := c.keyGen[key]; ok && existing.gen > maxGen {
			c.genMu.Unlock()
			// An older disk publication may outlive the catalog generation
			// that invalidated it. Preserve newer entries, not that old file.
			if c.disk != nil && !diskAlreadyBatched {
				d, r, f, u := c.disk.deleteBatchAtMostGen([]string{key}, maxGen)
				diskRem += d
				retired += r
				failed += f
				uncertain = uncertain || u
				c.disk.delIfOlderGen(key, maxGen+1)
			}
			return 0, diskRem, retired, failed, uncertain
		}
	}
	st, _, _, _ := c.beginNextGenLocked(key)
	if c.mem.delIfGenAtMost(key, maxGen) {
		memRem = 1
	}
	st.inMem = c.mem.hasKey(key)
	if !st.inMem {
		st.memBytes = 0
	}
	c.genMu.Unlock()
	if c.disk != nil {
		if !diskAlreadyBatched {
			d, r, f, u := c.disk.deleteBatchAtMostGen([]string{key}, maxGen)
			diskRem += d
			retired += r
			failed += f
			uncertain = uncertain || u
		}
		if maxGen == math.MaxUint64 {
			c.disk.del(key)
		} else {
			c.disk.delIfOlderGen(key, maxGen+1)
		}
		if c.disk.unrecoverableInvalidation.Load() {
			uncertain = true
		}
	}
	c.finishKeyOp(st)
	return memRem, diskRem, retired, failed, uncertain
}

// Purge clears both tiers.
func (c *Cache) Purge() {
	_, _ = c.PurgeResult()
}

// PurgeResult clears both tiers using the shared invalidation and tombstone
// engine and returns the structured durability outcome (#668).
func (c *Cache) PurgeResult() (InvalidateResult, error) {
	if c != nil {
		c.genMu.Lock()
		c.routePolicyFloor = nil
		c.globalPolicyFloorGen = c.genSeq.Load() + 1
		c.genMu.Unlock()
	}
	return c.InvalidateScope(context.Background(), NormalizedSelector{
		Kind:       SelectorAll,
		BroadScope: true,
	}, InvalidateOptions{})
}

// DiskWriteHealth reports the disk tier's cumulative write failures and
// whether disk persistence is failing. ok is false when there is no disk
// tier (or c is nil).
func (c *Cache) DiskWriteHealth() (failures int64, failing, ok bool) {
	if c == nil || c.disk == nil {
		return 0, false, false
	}
	return c.disk.writeFails.Load(), c.disk.writeState.Load() == diskWriteFailing, true
}

// DiskWriteStatus reports whether disk persistence has been observed and if
// it is failing, including cleanup and recovery. ok is false without a disk tier.
func (c *Cache) DiskWriteStatus() (observed, failing, ok bool) {
	if c == nil || c.disk == nil {
		return false, false, false
	}
	state := c.disk.writeState.Load()
	return state != diskWriteUnknown, state == diskWriteFailing, true
}

// key derives the primary cache key from method, host, and request URI.
//
// It never includes a credential, a cookie or any other request header: the key
// space is exactly (method, host, target), and reuse restrictions are enforced
// by the stored entry's policy instead. Deriving a key from Authorization would
// turn a leak into a silent per-credential cache.
func key(r *http.Request) string {
	return keyFor(r.Method, r.Host, r.URL.RequestURI())
}

func keyFor(method, host, requestURI string) string {
	return method + "\n" + strings.ToLower(host) + "\n" + requestURI
}

// lookup resolves a request to a stored entry, following the per-URL Vary stub
// when present. It returns the entry, the effective storage key it lives under
// (the base key, or a variant key for Vary responses), and whether it was found.
//
// The stub's membership list is authoritative: a variant key the stub does not
// claim is a miss even when the store still holds something under it. That is
// what stops an invalidated variant from becoming reachable again, and what
// makes a pre-#132 stub (which records no membership) fail closed.
func (c *Cache) lookup(base string, r *http.Request) (*Entry, string, bool) {
	e, effKey, _, ok := c.lookupForPolicy(base, r, c.Policy())
	return e, effKey, ok
}

func (c *Cache) lookupForPolicy(base string, r *http.Request, pol CachePolicy) (*Entry, string, string, bool) {
	e, ok := c.get(base)
	if !ok {
		effKey := base
		if pol.MultiRouteOverlap && pol.RouteScope != "" {
			effKey = routeVariantKey(base, pol.RouteScope, nil, r)
		}
		return nil, effKey, "", false
	}
	maxGen := c.genSeq.Load()
	if sensitiveVaryEntry(e) {
		c.cleanupSensitiveVary(base, e, maxGen)
		return nil, base, "vary_sensitive_rejected", false
	}
	if e.IsVaryStub {
		vary := e.Vary
		if e.RouteVary != nil {
			rv, exists := e.RouteVary[pol.RouteScope]
			if !exists {
				effKey := routeVariantKey(base, pol.RouteScope, nil, r)
				return nil, effKey, "route_ownership_mismatch", false
			}
			vary = rv
		} else if pol.RouteScope != "" && e.RouteScope != pol.RouteScope {
			effKey := routeVariantKey(base, pol.RouteScope, nil, r)
			return nil, effKey, "route_ownership_mismatch", false
		}
		if reason := varyRejectionFields(r, pol.varyGuard, vary); reason != "" {
			if varyRejectionFields(nil, pol.varyGuard, vary) != "" {
				c.cleanupSensitiveVary(base, e, maxGen)
			}
			return nil, base, reason, false
		}
		vk := routeVariantKey(base, pol.RouteScope, vary, r)
		if !e.ownsVariant(vk) {
			return nil, vk, "", false
		}
		ve, ok := c.get(vk)
		if !ok {
			return nil, vk, "", false
		}
		vMaxGen := c.genSeq.Load()
		if reason := varyRejectionEntry(r, pol.varyGuard, ve); reason != "" {
			if sensitiveVaryEntry(ve) || varyRejectionEntry(nil, pol.varyGuard, ve) != "" {
				c.cleanupSensitiveVary(base, e, vMaxGen)
			}
			return nil, vk, reason, false
		}
		if pol.RouteScope != "" || ve.RouteScope != "" {
			if ve.RouteScope != pol.RouteScope || ve.RouteEpoch != pol.RouteEpoch {
				return nil, vk, "route_ownership_mismatch", false
			}
		}
		return ve, vk, "", true
	}
	if reason := varyRejectionEntry(r, pol.varyGuard, e); reason != "" {
		if sensitiveVaryEntry(e) || varyRejectionEntry(nil, pol.varyGuard, e) != "" {
			c.cleanupSensitiveVary(base, e, maxGen)
		}
		return nil, base, reason, false
	}
	if pol.RouteScope != "" || e.RouteScope != "" {
		if e.RouteScope != pol.RouteScope || e.RouteEpoch != pol.RouteEpoch {
			effKey := base
			if pol.MultiRouteOverlap && pol.RouteScope != "" {
				effKey = routeVariantKey(base, pol.RouteScope, nil, r)
			}
			return nil, effKey, "route_ownership_mismatch", false
		}
	}
	return e, base, "", true
}

// store writes an entry to the cache. A response without Vary is stored directly
// under the base key. A Vary response is stored under a per-variant key, and the
// stub under the base key records both the varied field names and every variant
// key the resource owns, so a later invalidation can remove all of them.
func (c *Cache) store(base string, r *http.Request, e *Entry) {
	c.storeCaptured(base, r, e, nil)
}

func (c *Cache) setCaptured(k string, e *Entry, stream *diskStreamCapture) bool {
	return c.setCapturedWithStartGen(k, e, stream, 0, false)
}

func (c *Cache) setCapturedWithStartGen(k string, e *Entry, stream *diskStreamCapture, startGen uint64, hasStartGen bool) bool {
	stored, _ := c.publishCapturedWithStartGen(k, e, stream, startGen, hasStartGen)
	return stored
}

// The returned generation belongs to this publication, not a later replacement,
// and is the upper bound for any membership-publication rollback.
func (c *Cache) publishCapturedWithStartGen(k string, e *Entry, stream *diskStreamCapture, startGen uint64, hasStartGen bool) (bool, uint64) {
	if stream == nil {
		stored, _, gen := c.setCoreWithStartGen(k, e, startGen, hasStartGen, nil)
		return stored, gen
	}
	if c.disk == nil {
		return false, 0
	}
	c.genMu.Lock()
	if e != nil && !e.IsVaryStub {
		curPol := c.Policy()
		if e.tagPolicyTracked {
			if curPol.TagHeaderCount > 0 && (e.ingestedTagHeaderCount != curPol.TagHeaderCount || e.ingestedTagHeaders != curPol.TagHeaders) {
				c.genMu.Unlock()
				return false, 0
			}
		} else {
			e.ingestedTagHeaderCount = curPol.TagHeaderCount
			e.ingestedTagHeaders = curPol.TagHeaders
			e.tagPolicyTracked = true
		}
	}
	if hasStartGen && e != nil && (c.isPublicationFencedLocked(startGen, k, e.Tags, nil) || c.isPolicyPublicationFencedLocked(startGen, e)) {
		c.genMu.Unlock()
		return false, 0
	}
	if e != nil && len(e.Tags) > 0 {
		if _, host, _, _, ok := parseBaseKeyParts(k); ok {
			if !c.canReserveTagLinksLocked(host, baseKeyOf(k), e.Tags) {
				c.genMu.Unlock()
				c.recordKeyDecision(k, "tag_capture_rejected", decisionOrigin{})
				c.tagSkipped(TagSkipIndexLimit)
				return false, 0
			}
		}
	}
	st, gen, prevGen, hadPrev := c.beginNextGenLocked(k)
	c.mem.del(k)
	st.inMem = false
	st.memBytes = 0
	if e != nil {
		c.indexKeyEntryLocked(st, e)
	}
	c.genMu.Unlock()
	blob, ok := c.disk.publishStreamWithGenFull(k, e, stream, gen, startGen, hasStartGen, nil)
	if !ok {
		c.genMu.Lock()
		if c.keyGen[k] == st && st.gen == gen {
			if hadPrev {
				st.gen = prevGen
			} else {
				st.gen = 0
			}
		}
		c.genMu.Unlock()
		c.disk.delIfOlderGen(k, gen)
		c.finishKeyOp(st)
		return false, 0
	}
	e.diskBody = blob
	c.genMu.Lock()
	st.diskBytes = blob.fileSize
	c.genMu.Unlock()
	if c.onAfterDiskPublication != nil {
		c.onAfterDiskPublication(k, gen)
	}
	c.genMu.Lock()
	fencedAfterDisk := hasStartGen && (c.isPublicationFencedLocked(startGen, k, e.Tags, nil) || c.isPolicyPublicationFencedLocked(startGen, e))
	c.genMu.Unlock()
	if fencedAfterDisk {
		c.delOneIfGenAtMost(k, gen)
		c.finishKeyOp(st)
		return false, 0
	}
	c.finishKeyOp(st)
	return true, gen
}

func (c *Cache) storeCaptured(base string, r *http.Request, e *Entry, stream *diskStreamCapture) bool {
	return c.storeCapturedWithStartGen(base, r, e, stream, 0, false)
}

func (c *Cache) storeCapturedWithStartGen(base string, r *http.Request, e *Entry, stream *diskStreamCapture, startGen uint64, hasStartGen bool) (stored bool) {
	return c.storeCapturedWithPolicy(base, r, e, stream, c.Policy(), startGen, hasStartGen)
}

func (c *Cache) storeCapturedWithPolicy(base string, r *http.Request, e *Entry, stream *diskStreamCapture, pol CachePolicy, startGen uint64, hasStartGen bool) (stored bool) {
	defer func() {
		if stored {
			c.recordKeyDecision(base, "response_stored", originOf(r))
		} else {
			c.recordKeyDecision(base, "publication_failed_or_fenced", originOf(r))
		}
	}()
	if e == nil || pol.RouteEpoch == incompatibleRouteEpoch {
		return false
	}
	if reason := varyRejectionEntry(r, pol.varyGuard, e); reason != "" {
		c.recordDecision(r, reason)
		return false
	}
	e.RouteScope = pol.RouteScope
	e.RouteEpoch = pol.RouteEpoch
	e.BypassDigest = bypassPolicyDigest(pol)
	e.RouteConfigDigest = routeConfigDigest(pol)
	if len(e.Vary) == 0 && !pol.MultiRouteOverlap {
		return c.setCapturedWithStartGen(base, e, stream, startGen, hasStartGen)
	}
	vk := routeVariantKey(base, pol.RouteScope, e.Vary, r)

	c.varyMu.Lock()
	defer c.varyMu.Unlock()

	if hasStartGen && (c.isPublicationFenced(startGen, base, e, nil) || c.isPolicyPublicationFenced(startGen, e)) {
		return false
	}
	deleteGen := uint64(math.MaxUint64)
	if hasStartGen {
		deleteGen = startGen
	}
	stub := c.stubForRoute(base, pol.RouteScope, e.Vary, deleteGen)
	// The variant is published before the stub that points at it, so a lookup
	// following a freshly listed key always finds an entry there.
	stored, variantGen := c.publishCapturedWithStartGen(vk, e, stream, startGen, hasStartGen)
	if !stored {
		return false
	}
	if evicted := stub.addVariant(vk); evicted != "" {
		c.delOneIfGenAtMost(evicted, deleteGen)
	}
	// Route-level Vary ownership must have the same bound as representation
	// membership. Otherwise route churn retains an ever-growing map even as
	// addVariant evicts the old representations.
	if stub.RouteVary != nil {
		liveScopes := make(map[string]bool, len(stub.Variants))
		prefix := base + "\x00route\x1f"
		for _, member := range stub.Variants {
			if suffix, ok := strings.CutPrefix(member, prefix); ok {
				scope, _, _ := strings.Cut(suffix, "\x00")
				liveScopes[scope] = true
			}
		}
		for scope := range stub.RouteVary {
			if !liveScopes[scope] {
				delete(stub.RouteVary, scope)
			}
		}
		stub.Vary = mergeRouteVaryFields(stub.RouteVary)
	}
	var varTagSets [][]string
	c.genMu.Lock()
	for _, mvk := range stub.Variants {
		if vst := c.keyGen[mvk]; vst != nil && len(vst.tags) > 0 {
			varTagSets = append(varTagSets, vst.tags)
		}
	}
	c.genMu.Unlock()
	stub.Tags = mergeTagSets(varTagSets...)
	stubStored, _, stubGen := c.setCoreWithStartGen(base, stub, startGen, hasStartGen, nil)
	if !stubStored {
		c.delOneIfGenAtMost(vk, variantGen)
		return false
	}
	if (e.diskBody != nil && c.disk != nil && (!c.disk.hasKey(base) || !c.disk.hasKey(vk))) ||
		!c.hasStoredKey(base) || !c.hasStoredKey(vk) {
		c.delOneIfGenAtMost(vk, variantGen)
		c.delOneIfGenAtMost(base, stubGen)
		return false
	}
	return true
}

// stubForRoute returns the membership stub to publish for base. An existing stub with
// the same Vary field set is extended; a stub for a different Vary — the origin
// changed what it varies on — is replaced, and the variants it owned are deleted
// up to maxGen rather than deleting representations newer than the origin work.
func (c *Cache) stubForRoute(base, routeScope string, vary []string, maxGen uint64) *Entry {
	if routeScope == "" {
		if old, ok := c.get(base); ok && old.IsVaryStub {
			if old.RouteVary == nil && old.RouteScope == "" && sameFields(old.Vary, vary) {
				return old.Clone()
			}
			for _, vk := range old.Variants {
				c.delOneIfGenAtMost(vk, maxGen)
			}
		}
		return &Entry{IsVaryStub: true, Vary: append([]string(nil), vary...)}
	}
	routePrefix := base + "\x00route\x1f" + routeScope
	if old, ok := c.get(base); ok {
		if old.IsVaryStub {
			if old.RouteVary != nil {
				stub := old.Clone()
				if prevVary, hadRoute := stub.RouteVary[routeScope]; hadRoute && !sameFields(prevVary, vary) {
					kept := stub.Variants[:0]
					for _, vk := range stub.Variants {
						if vk == routePrefix || strings.HasPrefix(vk, routePrefix+"\x00") {
							c.delOneIfGenAtMost(vk, maxGen)
						} else {
							kept = append(kept, vk)
						}
					}
					stub.Variants = kept
				}
				stub.RouteVary[routeScope] = append([]string(nil), vary...)
				stub.RouteScope = routeScope
				stub.Vary = mergeRouteVaryFields(stub.RouteVary)
				return stub
			}
			if old.RouteScope == routeScope && sameFields(old.Vary, vary) {
				stub := old.Clone()
				stub.RouteVary = map[string][]string{routeScope: append([]string(nil), vary...)}
				return stub
			}
			for _, vk := range old.Variants {
				c.delOneIfGenAtMost(vk, maxGen)
			}
		}
	}
	return &Entry{
		IsVaryStub: true,
		RouteScope: routeScope,
		Vary:       append([]string(nil), vary...),
		RouteVary:  map[string][]string{routeScope: append([]string(nil), vary...)},
	}
}

func mergeRouteVaryFields(routeVary map[string][]string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, fields := range routeVary {
		for _, f := range fields {
			lower := strings.ToLower(strings.TrimSpace(f))
			if lower == "" {
				continue
			}
			if _, ok := seen[lower]; !ok {
				seen[lower] = struct{}{}
				out = append(out, f)
			}
		}
	}
	sort.Strings(out)
	return out
}

func routeVariantKey(base, routeScope string, vary []string, r *http.Request) string {
	if routeScope == "" {
		return variantKey(base, vary, r)
	}
	fields := normalizeFields(vary)
	var b strings.Builder
	b.WriteString(base)
	b.WriteByte(0x00)
	b.WriteString("route\x1f")
	b.WriteString(routeScope)
	for _, f := range fields {
		b.WriteByte(0x00)
		b.WriteString(f)
		b.WriteByte(0x1f)
		b.WriteString(varyRequestValue(r.Header, f))
	}
	return b.String()
}

// addVariant records vk in the stub, returning a variant key that must be
// deleted because the membership cap was reached. Membership is bounded so a
// pathological Vary cannot grow one entry without limit.
func (e *Entry) addVariant(vk string) (evicted string) {
	if e.ownsVariant(vk) {
		return ""
	}
	e.Variants = append(e.Variants, vk)
	if len(e.Variants) > maxVariantsPerResource {
		evicted = e.Variants[0]
		e.Variants = e.Variants[1:]
	}
	return evicted
}

// sameFields reports whether two Vary field lists name the same headers,
// ignoring order and case.
func sameFields(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	na := normalizeFields(a)
	nb := normalizeFields(b)
	for i := range na {
		if na[i] != nb[i] {
			return false
		}
	}
	return true
}

func normalizeFields(f []string) []string {
	out := make([]string, len(f))
	for i, v := range f {
		out[i] = strings.ToLower(strings.TrimSpace(v))
	}
	sort.Strings(out)
	return out
}

// variantKey derives a per-variant storage key from the base key and the
// request's values for the response's Vary header fields. Field names are
// lowercased and sorted so the key is independent of header order or case, and
// values are length-framed, so repeated field lines and their order cannot
// collapse into the first value or collide with another combination.
func variantKey(base string, vary []string, r *http.Request) string {
	fields := normalizeFields(vary)
	var b strings.Builder
	b.WriteString(base)
	for _, f := range fields {
		b.WriteByte(0x00)
		b.WriteString(f)
		b.WriteByte(0x1f)
		b.WriteString(varyRequestValue(r.Header, f))
	}
	return b.String()
}

// varyRequestValue encodes every line of a varied request header. The leading
// control byte and version make persisted entries from the old first-value
// encoding miss after upgrade, including entries for a single-valued request:
// an old entry may have been generated from additional values it did not key.
// Length framing distinguishes absent, empty, repeated and comma-containing
// values without relying on a separator inside an arbitrary field value.
func varyRequestValue(header http.Header, name string) string {
	values := header.Values(name)
	var b strings.Builder
	b.WriteString("\x00v2:")
	b.WriteString(strconv.Itoa(len(values)))
	for _, value := range values {
		b.WriteByte(':')
		b.WriteString(strconv.Itoa(len(value)))
		b.WriteByte(':')
		b.WriteString(value)
	}
	return b.String()
}

// Handler wraps next with cache lookup/store behavior. Only GET/HEAD responses
// that are cacheable per HTTP semantics are stored; an unsafe method is
// forwarded and, when it succeeds, invalidates what it changed.
func (c *Cache) Handler(next http.Handler) http.Handler {
	return c.handlerWithRoute(next, nil)
}

// HandlerForRoute wraps next with route-scoped cache policy, request-cookie
// bypass, route isolation, and proxy/CGI Vary guards (#623 / #672).
func (c *Cache) HandlerForRoute(next http.Handler, routeCfg RouteCacheConfig) http.Handler {
	return c.handlerWithRoute(next, &routeCfg)
}

func (c *Cache) handlerWithRoute(next http.Handler, routeCfg *RouteCacheConfig) http.Handler {
	var localCfg RouteCacheConfig
	if routeCfg != nil {
		localCfg = *routeCfg
		if c != nil && localCfg.Scope != "" {
			boundGen := &atomic.Uint64{}
			localCfg.boundGen = boundGen
			c.registerPendingRouteHandler(localCfg, boundGen)
		}
		routeCfg = &localCfg
	}
	var identity policyIdentityMemo
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = c.withExchange(r, routeCfg)
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			c.serveUnsafe(w, r, next)
			return
		}

		// Span over the lookup/decision only; the origin fetch on a miss keeps
		// its own (proxy) span. No-op unless the otel build wired a tracer.
		_, span := tracing.Active().Start(r.Context(), "cache.lookup")

		// A protocol upgrade leaves HTTP behind: the handler takes the connection
		// and speaks another protocol on it. There is no representation to look up
		// or store, and the handler must receive the untouched writer so it can
		// hijack. Only the cache is bypassed — authentication, rate limiting and
		// the WAF wrap outside this handler and still run.
		if isUpgradeRequest(r) {
			c.recordDecision(r, "upgrade_bypass")
			c.bypass(w, r, next, span)
			return
		}

		pol := c.effectivePolicy(routeCfg)

		// Route-scoped conservative request-cookie bypass (#623): skips both
		// lookup and storage before Range or normal cache handling.
		if bypassReason := evaluateCookieBypass(r, pol); bypassReason != "" {
			c.recordDecision(r, bypassReason)
			c.bypass(w, r, next, span)
			return
		}

		// Decision D05 (#107/#132) & #442 Option A (ADR 0024): when range_enabled
		// is false (default), a request carrying Range or If-Range bypasses the
		// cache before lookup and storage. When range_enabled is true, Option A
		// evaluates Range/If-Range against complete cached representations and
		// coordinates complete-object fills on eligible cold range misses.
		if isRangeRequest(r) {
			if !pol.RangeEnabled {
				c.recordDecision(r, "range_bypass")
				c.bypass(w, r, next, span)
				return
			}
			c.handleRangeRequest(w, r, next, pol, span)
			return
		}

		reqPolicy := parseRequestPolicy(r)
		if reqPolicy.NoStore {
			c.recordDecision(r, "request_no_store")
			// Request no-store opts this exchange out of the cache. It is not a
			// purge: an entry another client stored stays exactly as it was.
			c.bypass(w, r, next, span)
			return
		}

		c.serveOrFillFullWithIdentity(w, r, next, reqPolicy, identity.snapshot(pol), span)
	})
}

func (c *Cache) serveOrFillFull(w http.ResponseWriter, r *http.Request, next http.Handler, reqPolicy requestPolicy, pol CachePolicy, span tracing.Span) {
	identity := newPolicyIdentity(pol)
	c.serveOrFillFullWithIdentity(w, r, next, reqPolicy, &identity, span)
}

func (c *Cache) serveOrFillFullWithIdentity(w http.ResponseWriter, r *http.Request, next http.Handler, reqPolicy requestPolicy, identity *policyIdentity, span tracing.Span) {
	pol := identity.policy
	k := key(r)
	now := c.clock()
	effKey, served := c.serveCachedWithIdentity(w, r, next, k, reqPolicy, identity, now, span)
	if served {
		return
	}
	if pol.Lock && pol.RouteEpoch != incompatibleRouteEpoch {
		c.fillOrWait(w, r, next, k, effKey, reqPolicy, pol, span, effKey == k)
		return
	}
	span.SetString("cache.status", "MISS")
	span.End()
	c.fetchAndStoreWithPolicy(w, r, next, now, pol, nil)
}

func (c *Cache) serveCachedIfReusableWithPolicy(w http.ResponseWriter, r *http.Request, next http.Handler, base string, reqPolicy requestPolicy, pol CachePolicy, now time.Time, span tracing.Span) (effKey string, served bool) {
	identity := newPolicyIdentity(pol)
	return c.serveCachedWithIdentity(w, r, next, base, reqPolicy, &identity, now, span)
}

func (c *Cache) serveCachedWithIdentity(w http.ResponseWriter, r *http.Request, next http.Handler, base string, reqPolicy requestPolicy, identity *policyIdentity, now time.Time, span tracing.Span) (effKey string, served bool) {
	pol := identity.policy
	for attempt := 0; attempt < 2; attempt++ {
		e, k, rejectReason, ok := c.lookupForPolicy(base, r, pol)
		effKey = k
		if !ok {
			if rejectReason != "" {
				c.recordDecision(r, rejectReason)
			}
			return effKey, false
		}
		if !e.matchesVary(r) {
			return effKey, false
		}
		decision, reason := c.reuseDecisionWithIdentity(e, r, reqPolicy, identity, now)
		switch decision {
		case reuseHit:
			if !c.serve(w, r, e, stateHit, now) {
				continue
			}
			span.SetString("cache.status", "HIT")
			span.End()
			return effKey, true
		case reuseStale:
			handled, reused := c.serveWithOutcome(w, r, e, stateStale, now)
			if !handled {
				continue
			}
			span.SetString("cache.status", "STALE")
			span.End()
			// Start the background refresh before returning, so the lease
			// is taken while this request still holds its generation.
			if reused {
				c.startRevalidateWithPolicy(effKey, r, next, e, pol)
			}
			return effKey, true
		case reuseValidate:
			c.recordDecision(r, "revalidation_required")
			span.SetString("cache.status", "VALIDATE")
			span.End()
			c.validateAndServeWithPolicy(w, r, next, e, effKey, pol, now)
			return effKey, true
		default:
			if reason != "" {
				c.recordDecision(r, reason)
			} else if hasHeaderField(r.Header, "Authorization") && !e.SharedAuthReuse {
				c.recordDecision(r, "auth_reuse_restricted")
			}
			return effKey, false
		}
	}
	return effKey, false
}

func (c *Cache) serveDownstreamWithStrip(w http.ResponseWriter, r *http.Request, next http.Handler) {
	pol := c.Policy()
	if !pol.StripTagHeaders || pol.TagHeaderCount == 0 {
		next.ServeHTTP(w, r)
		w.Header().Del("X-Jul-WAF-Event")
		return
	}
	tagHeaders := pol.TagHeaderSlice()
	sw := &statusWriter{
		ResponseWriter:  w,
		stripTagHeaders: true,
		tagHeaders:      tagHeaders,
	}
	next.ServeHTTP(respwriter.Wrap(sw, w), r)
	if !sw.wroteHeader && !sw.hijacked {
		w.Header().Del("X-Jul-WAF-Event")
		stripConfiguredTagHeaders(w.Header(), tagHeaders)
	}
}

// bypass forwards the request with the untouched writer and stores nothing.
func (c *Cache) bypass(w http.ResponseWriter, r *http.Request, next http.Handler, span tracing.Span) {
	span.SetString("cache.status", stateBypass)
	span.End()
	w.Header().Set("X-Cache", stateBypass)
	c.serveDownstreamWithStrip(w, r, next)
}

// reuseKind is the decision taken for a request that matched a stored entry.
type reuseKind int

const (
	// reuseNone means the entry cannot answer this request at all; fetch fresh.
	reuseNone reuseKind = iota
	// reuseHit means the entry is fresh and reusable as it stands.
	reuseHit
	// reuseStale means the entry may be served stale while it refreshes.
	reuseStale
	// reuseValidate means the entry may only be reused after a successful
	// synchronous validation against the origin.
	reuseValidate
)

// reuseDecision is the single gate every reuse passes through. Concentrating the
// rules here — rather than spreading them over the serve paths — is what makes
// the shared-cache contract auditable.
func reuseDecision(e *Entry, r *http.Request, p requestPolicy, now time.Time) reuseKind {
	if hasHeaderField(r.Header, "Authorization") && !e.SharedAuthReuse {
		// RFC 9111 §3.5 is not a freshness rule: no amount of revalidation makes
		// a response the origin never marked shareable usable for an
		// authenticated request. Fetch a response of this request's own.
		return reuseNone
	}

	mustValidate := p.MustValidate || e.RequiresValidation
	if !mustValidate {
		if e.Fresh(now) {
			return reuseHit
		}
		// must-revalidate / proxy-revalidate forbid serving a stale response
		// without contacting the origin (RFC 9111 §5.2.2.2, §5.2.2.8). Jul's
		// global stale_while_revalidate and stale_if_error settings never
		// override that, and neither does an explicit stale-if-error.
		if !e.MustRevalidate && e.ServableStale(now) {
			return reuseStale
		}
	}
	if e.ETag == "" && e.LastModified == "" {
		// Nothing to make a conditional request with. RFC 9111 §4.3.2: fetch a
		// complete new response rather than serve the stored one.
		return reuseNone
	}
	return reuseValidate
}

func (c *Cache) reuseDecisionWithPolicy(e *Entry, r *http.Request, p requestPolicy, pol CachePolicy, now time.Time) (reuseKind, string) {
	identity := newPolicyIdentity(pol)
	return c.reuseDecisionWithIdentity(e, r, p, &identity, now)
}

func (c *Cache) reuseDecisionWithIdentity(e *Entry, r *http.Request, p requestPolicy, identity *policyIdentity, now time.Time) (reuseKind, string) {
	pol := identity.policy
	if hasHeaderField(r.Header, "Authorization") && !e.SharedAuthReuse {
		return reuseNone, "auth_reuse_restricted"
	}
	if pol.BypassAnyCookie || pol.BypassCookieCount > 0 {
		if (e.Evidence == nil || e.Evidence.Flags&evidenceNoRequestCookies == 0) && e.BypassDigest != identity.bypassDigest {
			return reuseNone, "route_policy_mismatch"
		}
	}
	if e.Evidence != nil && e.Evidence.PolicyID == identity.digest {
		return reuseDecision(e, r, p, now), ""
	}
	if e.Evidence == nil && !pol.HasRouteDefaultTTL && !pol.HasMaxTTL && !pol.HasRouteSWR && !pol.HasRouteSIE {
		return reuseDecision(e, r, p, now), ""
	}

	respPol := parseResponsePolicy(e.Header)
	refNow := e.CreatedAt
	if e.Evidence != nil {
		if e.Evidence.ValidatedAt != 0 {
			refNow = evidenceTime(e.Evidence.ValidatedAt)
		} else if e.Evidence.InsertedAt != 0 {
			refNow = evidenceTime(e.Evidence.InsertedAt)
		}
	}
	ttl, swr, _, ok := c.freshnessDecision(e.Status, e.Header, respPol, refNow, pol)
	if !ok {
		return reuseNone, "route_policy_mismatch"
	}
	effExpiresAt := e.CreatedAt.Add(ttl)
	if !e.ExpiresAt.IsZero() && effExpiresAt.After(e.ExpiresAt) {
		effExpiresAt = e.ExpiresAt
	}
	var effStaleUntil time.Time
	if e.Evidence != nil && e.Evidence.Flags&evidenceStaleIfError != 0 {
		sie := c.staleOnErrorWindowWithPolicy(e, pol)
		if sie <= 0 {
			effStaleUntil = effExpiresAt
		} else {
			effStaleUntil = refNow.Add(sie)
			if !e.StaleUntil.IsZero() && effStaleUntil.After(e.StaleUntil) {
				effStaleUntil = e.StaleUntil
			}
		}
	} else {
		effStaleUntil = effExpiresAt.Add(swr)
		if !e.StaleUntil.IsZero() && effStaleUntil.After(e.StaleUntil) {
			effStaleUntil = e.StaleUntil
		}
	}

	mustValidate := p.MustValidate || e.RequiresValidation
	if !mustValidate {
		if now.Before(effExpiresAt) {
			return reuseHit, ""
		}
		if !e.MustRevalidate && now.Before(effStaleUntil) {
			return reuseStale, ""
		}
	}
	if e.ETag == "" && e.LastModified == "" {
		if (!e.ExpiresAt.IsZero() && effExpiresAt.Before(e.ExpiresAt) && now.Before(e.ExpiresAt)) ||
			(!e.StaleUntil.IsZero() && effStaleUntil.Before(e.StaleUntil) && now.Before(e.StaleUntil)) {
			return reuseNone, "route_policy_mismatch"
		}
		return reuseNone, ""
	}
	return reuseValidate, ""
}

// serveUnsafe forwards a request whose method the cache never stores, and
// invalidates the representations a successful state-changing request made
// obsolete (RFC 9111 §4.4).
func (c *Cache) serveUnsafe(w http.ResponseWriter, r *http.Request, next http.Handler) {
	if !isUnsafeMethod(r.Method) {
		// OPTIONS and TRACE change nothing; CONNECT never has a representation.
		c.serveDownstreamWithStrip(w, r, next)
		return
	}
	pol := c.Policy()
	tagHeaders := pol.TagHeaderSlice()
	strip := pol.StripTagHeaders && pol.TagHeaderCount > 0
	sw := &statusWriter{
		ResponseWriter:  w,
		stripTagHeaders: strip,
		tagHeaders:      tagHeaders,
	}
	next.ServeHTTP(respwriter.Wrap(sw, w), r)
	if !sw.wroteHeader && !sw.hijacked && strip {
		stripConfiguredTagHeaders(w.Header(), tagHeaders)
	}
	if !invalidatingStatus(sw.status) {
		// A failed, hijacked, timed-out or canceled request changed nothing the
		// cache can prove, so it invalidates nothing.
		return
	}
	c.invalidateFor(r, w.Header())
}

// fetchAndStoreWithPolicy runs the upstream handler, streams the response to the client,
// and stores it if cacheable. The handler receives a capability-transparent
// wrapper, so enabling the cache neither removes nor invents an optional
// ResponseWriter interface.
func (c *Cache) fetchAndStoreWithPolicy(w http.ResponseWriter, r *http.Request, next http.Handler, now time.Time, pol CachePolicy, onAbandon func()) bool {
	opID, startGen := c.beginInflightOriginOp()
	defer c.endInflightOriginOp(opID)

	var tagSkipReason string
	cw := &cacheWriter{
		ResponseWriter:  w,
		limit:           pol.MaxEntryBytes,
		memLimit:        pol.MemoryCapBytes(),
		memBudgetLimit:  pol.MemoryMaxBytes,
		disk:            c.disk,
		acct:            c.newCaptureAccount(),
		onAbandon:       onAbandon,
		tagHeaders:      pol.TagHeaderSlice(),
		stripTagHeaders: pol.StripTagHeaders,
	}
	cw.acct.onFailure = func() { c.recordDecision(r, "disk_capture_failed") }
	cw.onDecision = func(reason string) { c.recordDecision(r, reason) }
	cw.acct.onSkip = func(reason string) { c.captureSkipped(reason); c.recordDecision(r, "capture_"+reason) }
	cw.headerCheck = func(code int, h http.Header) bool {
		if reason := varyRejectionHeader(r, pol.varyGuard, w.Header()); reason != "" {
			c.recordDecision(r, reason)
			return false
		}
		if pol.TagHeaderCount > 0 {
			if _, _, skip := extractOriginTags(h, pol.TagHeaderSlice()); skip != "" {
				tagSkipReason = skip
				return false
			}
		}
		reason := c.storageReason(r, code, h, c.clock(), pol)
		if reason != "" {
			c.recordDecision(r, reason)
		}
		return reason == ""
	}
	defer cw.releaseCapture()
	w.Header().Set("X-Cache", stateMiss)
	// Captured after X-Cache is set, so that field cancels out of the stored
	// entry the same way any other outer-layer pre-set field does (#332),
	// rather than needing its own denylist entry in buildEntry.
	cw.entrySnapshot = cloneHeader(w.Header())
	next.ServeHTTP(respwriter.Wrap(cw, w), r)
	if !cw.wroteHeader && !cw.hijacked {
		cw.snapshot = headerDifference(w.Header(), cw.entrySnapshot)
		if cw.headerCheck != nil && !cw.headerCheck(http.StatusOK, cw.snapshot) {
			cw.dropCapture()
		}
		if cw.stripTagHeaders && len(cw.tagHeaders) > 0 {
			stripOriginTagHeadersFromResponse(w.Header(), cw.entrySnapshot, cw.tagHeaders)
		}
		w.Header().Del("X-Jul-WAF-Event")
	}

	if tagSkipReason != "" {
		c.recordDecision(r, "tag_capture_rejected")
		c.tagSkipped(tagSkipReason)
		return false
	}
	if !cw.storable() || cw.writeErr != nil || r.Context().Err() != nil {
		c.recordDecision(r, "capture_not_stored")
		return false
	}
	// cw.snapshot, not w.Header(): layers outside the cache (compression in
	// particular) mutate the shared header map after cacheWriter.WriteHeader
	// returns, and cw.buf only ever holds the bytes the handler itself wrote.
	// Reading w.Header() here would pair a header from one layer with a body
	// captured at another (#326). cw.snapshot is also already the multiset
	// difference against cw.entrySnapshot, so a field an outer layer pre-set
	// before the handler ran — X-Request-ID, the X-Cache line just above — is
	// not in it at all (#332).
	h := cw.snapshot
	if h == nil {
		h = w.Header()
	}
	if e := c.buildEntryFromCapture(r, cw.status, h, cw.buf.Bytes(), cw.bodyLen, cw.diskStream != nil, now, pol); e != nil {
		stored := c.storeCapturedWithPolicy(key(r), r, e, cw.diskStream, pol, startGen, true)
		return stored
	}
	return false
}

// startRevalidateWithPolicy launches the background refresh of a stale entry. It must be
// called from the originating request's ServeHTTP, before it returns:
//
//  1. it acquires the handler generation's background lease first, so the
//     generation cannot retire — and close the gRPC connections, plugin
//     runtimes and static roots the captured next handler uses — while the
//     refresh runs. Acquisition fails cleanly on a retiring generation or when
//     no lease is installed, in which case no refresh starts and the stale
//     entry simply expires normally;
//  2. it deduplicates per (effective key, generation), so a burst of concurrent
//     stale hits produces exactly one origin request;
//  3. it clones the request onto the leased context here, not in the goroutine,
//     because the originating *http.Request must not be touched after
//     ServeHTTP returns.
func (c *Cache) startRevalidateWithPolicy(effKey string, r *http.Request, next http.Handler, stale *Entry, pol CachePolicy) {
	ctx, release, ok := background.Acquire(r.Context(), background.OpCacheRevalidate)
	if !ok {
		c.observeRevalidation(outcomeNoLease)
		c.log.Debug("cache: background revalidation not started",
			"operation", background.OpCacheRevalidate.String(), "reason", "no generation lease available")
		return
	}
	gen, _ := background.Generation(r.Context())
	k := revalidateKey{
		key:         effKey,
		gen:         gen,
		route:       pol.RouteScope,
		routeConfig: routeConfigDigest(pol),
	}

	call, leader := c.beginRevalidate(k)
	if !leader {
		release()
		c.observeRevalidation(outcomeDeduplicated)
		return
	}

	ctx = withRefresh(ctx, r.Context())
	origReq := r.Clone(ctx)
	req := conditionalRequest(r.Clone(ctx), stale)
	opID, startGen := c.beginInflightOriginOp()

	go func() {
		defer release()
		defer c.endInflightOriginOp(opID)
		c.revalidateWithPolicy(ctx, k, req, origReq, next, stale, call, startGen, pol)
	}()
}

// conditionalRequest turns req into the conditional GET that validates stale.
// The client's own conditional headers are replaced, not merged: the cache is
// asking whether ITS stored representation is still current, and a client
// If-None-Match would otherwise let the origin answer a different question.
func conditionalRequest(req *http.Request, stale *Entry) *http.Request {
	req.Body = http.NoBody
	req.Header.Del("If-None-Match")
	req.Header.Del("If-Modified-Since")
	req.Header.Del("Range")
	req.Header.Del("If-Range")
	// RFC 9110 §13.1.2 precedence: an entity tag is the strong validator and is
	// preferred whenever the origin supplied one; Last-Modified is the fallback.
	if stale.ETag != "" {
		req.Header.Set("If-None-Match", stale.ETag)
	} else if stale.LastModified != "" {
		req.Header.Set("If-Modified-Since", stale.LastModified)
	}
	return req
}

// revalidateWithPolicy refreshes a stale entry using a conditional request. It runs on the
// leased background context: independent of the client that triggered it, but
// canceled by process shutdown, generation retirement, and the lease's bounded
// operation deadline.
//
// It never mutates the published stale entry. Every update publishes a clone and
// replaces the stored pointer under the tier's own lock. The deferred cleanup
// removes the call state and releases every waiter on all paths, including a
// panic in the downstream handler.
func (c *Cache) revalidateWithPolicy(ctx context.Context, k revalidateKey, req, origReq *http.Request, next http.Handler, stale *Entry, call *revalidateCall, startGen uint64, pol CachePolicy) {
	defer func() {
		// Ordering matters: drop the call state first so a later stale hit can
		// start a fresh refresh the instant a waiter is released.
		c.endRevalidate(k, call)
		if v := recover(); v != nil {
			call.finish(nil, outcomePanic, errRevalidatePanic)
			c.observeRevalidation(outcomePanic)
			// The panic value is unbounded, request-influenced data; log only
			// that it happened, consistent with the request-path recoverer.
			c.log.Error("cache: background revalidation panicked",
				"operation", background.OpCacheRevalidate.String(), "generation", k.gen)
			return
		}
		// A leader that returned without publishing an outcome (an impossible
		// path today) must still release its waiters rather than strand them.
		call.finish(nil, outcomeCanceled, context.Canceled)
	}()

	var tagSkipReason string
	rec := c.newRecorder(pol)
	c.observeRecorder(rec, req)
	rec.headerCheck = func(code int, h http.Header) bool {
		if code == http.StatusNotModified || code >= 500 {
			return true
		}
		if pol.TagHeaderCount > 0 {
			if _, _, skip := extractOriginTags(h, pol.TagHeaderSlice()); skip != "" {
				tagSkipReason = skip
				return false
			}
		}
		reason := c.storageReason(req, code, h, c.clock(), pol)
		if reason != "" {
			c.recordDecision(req, reason)
		}
		return reason == ""
	}
	defer rec.releaseCapture()
	next.ServeHTTP(rec, req)
	now := c.clock()

	// The handler may have returned early because the operation was canceled.
	// A canceled refresh must not be mistaken for an origin outage, so it never
	// extends the stale-if-error window.
	if err := ctx.Err(); err != nil {
		call.finish(nil, outcomeCanceled, err)
		c.observeRevalidation(outcomeCanceled)
		c.log.Debug("cache: background revalidation canceled",
			"operation", background.OpCacheRevalidate.String(), "generation", k.gen, "reason", err.Error())
		return
	}

	if tagSkipReason != "" {
		c.recordDecision(req, "tag_capture_rejected")
		c.tagSkipped(tagSkipReason)
		c.deleteAtMostGen(baseKeyOf(k.key), startGen)
		c.delOneIfGenAtMost(k.key, startGen)
		call.finish(nil, outcomeUncacheable, nil)
		c.observeRevalidation(outcomeUncacheable)
		return
	}

	switch {
	case rec.status == http.StatusNotModified:
		// Upstream confirms freshness: republish a merged clone under the same
		// (variant) key it already lives at.
		refreshed, action, reason := c.merge304DecisionWithPolicy(origReq, stale, rec.header, now, pol)
		if reason != "" {
			c.recordDecision(req, reason)
		}
		switch action {
		case mergeReplace:
			if c.setIfNotFenced(k.key, refreshed, startGen, stale.Tags) {
				c.delOneIfGenAtMost(k.key, startGen)
				call.finish(nil, outcomeUncacheable, nil)
				c.observeRevalidation(outcomeUncacheable)
				return
			}
			call.finish(refreshed, outcomeNotModified, nil)
			c.observeRevalidation(outcomeNotModified)
		case mergeDiscard:
			// The 304 changed the representation's keying or made it
			// unstorable; dropping the pre-validation generation is the only safe outcome.
			c.deleteAtMostGen(baseKeyOf(k.key), startGen)
			c.delOneIfGenAtMost(k.key, startGen)
			call.finish(nil, outcomeUncacheable, nil)
			c.observeRevalidation(outcomeUncacheable)
		}

	case rec.status >= 500:
		// Upstream error during revalidation: extend the stale-if-error window
		// so the entry stays servable while the backend recovers. The published
		// entry is replaced by a clone, never edited in place.
		errVaryReason := varyRejectionEntry(origReq, pol.varyGuard, stale)
		if errVaryReason == "" {
			errVaryReason = varyRejectionHeader(origReq, pol.varyGuard, rec.header)
		}
		p5xx := parseResponsePolicy(rec.header)
		if errVaryReason != "" {
			c.recordDecision(req, errVaryReason)
			c.deleteAtMostGen(baseKeyOf(k.key), startGen)
			c.delOneIfGenAtMost(k.key, startGen)
		} else if !p5xx.NoStore && !p5xx.Private && !hasHeaderField(rec.header, "Set-Cookie") {
			if sie := c.staleOnErrorWindowWithPolicy(stale, pol); sie > 0 {
				c.recordDecision(req, "stale_if_error")
				refreshed := stale.Clone()
				refreshed.StaleUntil = now.Add(sie)
				markStaleIfError(refreshed)
				if !c.setIfNotFenced(k.key, refreshed, startGen, stale.Tags) {
					c.recordDecision(req, "stale_if_error_extended")
					call.finish(refreshed, outcomeOriginError, nil)
					c.observeRevalidation(outcomeOriginError)
					return
				}
			}
		}
		call.finish(nil, outcomeOriginError, nil)
		c.observeRevalidation(outcomeOriginError)

	case !rec.storable():
		c.recordDecision(req, "capture_not_stored")
		if varyRejectionHeader(origReq, pol.varyGuard, rec.header) != "" {
			c.deleteAtMostGen(baseKeyOf(k.key), startGen)
			c.delOneIfGenAtMost(k.key, startGen)
		}
		call.finish(nil, outcomeUncacheable, nil)
		c.observeRevalidation(outcomeUncacheable)

	default:
		e := c.buildEntryFromCapture(req, rec.status, rec.header, rec.body.Bytes(), rec.bodyLen, rec.diskStream != nil, now, pol)
		if !c.captureMatchesRequest(e, origReq) || !c.storeCapturedWithPolicy(key(req), req, e, rec.diskStream, pol, startGen, true) {
			if varyRejectionHeader(origReq, pol.varyGuard, rec.header) != "" {
				c.deleteAtMostGen(baseKeyOf(k.key), startGen)
				c.delOneIfGenAtMost(k.key, startGen)
			}
			call.finish(nil, outcomeUncacheable, nil)
			c.observeRevalidation(outcomeUncacheable)
			return
		}
		call.finish(e, outcomeStored, nil)
		c.observeRevalidation(outcomeStored)
	}
}

func (c *Cache) newRecorder(pol CachePolicy) *recorder {
	return &recorder{
		header:          http.Header{},
		limit:           pol.MaxEntryBytes,
		memLimit:        pol.MemoryCapBytes(),
		memBudgetLimit:  pol.MemoryMaxBytes,
		disk:            c.disk,
		acct:            c.newCaptureAccount(),
		tagHeaders:      pol.TagHeaderSlice(),
		stripTagHeaders: pol.StripTagHeaders,
	}
}

// buildEntry constructs a cacheable Entry, or nil if the response must not be
// stored.
func (c *Cache) buildEntry(r *http.Request, status int, h http.Header, body []byte, now time.Time) *Entry {
	return c.buildEntryWithPolicy(r, status, h, body, now, c.Policy())
}

// storageReason is the capture admission owner; callers record its actual
// rejection without reconstructing policy from a later missing cache entry.
func (c *Cache) storageReason(r *http.Request, status int, h http.Header, now time.Time, pol CachePolicy) string {
	p := parseResponsePolicy(h)
	if _, _, ok := c.freshnessWithPolicy(status, h, p, now, pol); !ok {
		switch {
		case p.NoStore:
			return "response_no_store"
		case p.Private:
			return "response_private"
		case hasHeaderField(h, "Set-Cookie"):
			return "response_set_cookie"
		default:
			return "response_policy_rejected"
		}
	}
	if reason := varyRejectionHeader(r, pol.varyGuard, h); reason != "" {
		return reason
	}
	if hasHeaderField(r.Header, "Authorization") && !p.sharedAuthStorable() {
		return "auth_storage_restricted"
	}
	for _, name := range varyFields(h) {
		if name == "*" {
			return "vary_star"
		}
	}
	return ""
}

func (c *Cache) buildEntryWithPolicy(r *http.Request, status int, h http.Header, body []byte, now time.Time, pol CachePolicy) *Entry {
	return c.buildEntryFromCapture(r, status, h, body, int64(len(body)), false, now, pol)
}

func (c *Cache) buildEntryFromCapture(r *http.Request, status int, h http.Header, body []byte, bodyLen int64, streamBacked bool, now time.Time, pol CachePolicy) *Entry {
	if r.Method != http.MethodHead {
		if cl := declaredLength(h); cl >= 0 && bodyLen != cl {
			c.recordDecision(r, "capture_incomplete")
			return nil
		}
	}
	var parsedTags []string
	if pol.TagHeaderCount > 0 {
		var skipReason string
		parsedTags, _, skipReason = extractOriginTags(h, pol.TagHeaderSlice())
		if skipReason != "" {
			c.recordDecision(r, "tag_capture_rejected")
			c.tagSkipped(skipReason)
			return nil
		}
	}
	p := parseResponsePolicy(h)
	ttl, swr, ok := c.freshnessWithPolicy(status, h, p, now, pol)
	if !ok {
		c.recordDecision(r, c.storageReason(r, status, h, now, pol))
		return nil
	}
	if reason := varyRejectionHeader(r, pol.varyGuard, h); reason != "" {
		c.recordDecision(r, reason)
		return nil
	}
	// A response produced FOR an authenticated request enters the shared cache
	// only with the origin's explicit permission. See sharedAuthStorable for why
	// this is stricter than the §3.5 reuse rule.
	if hasHeaderField(r.Header, "Authorization") && !p.sharedAuthStorable() {
		c.recordDecision(r, "auth_storage_restricted")
		return nil
	}

	stored := cloneHeader(h)
	removeHopByHop(stored)
	if pol.StripTagHeaders && pol.TagHeaderCount > 0 {
		stripConfiguredTagHeaders(stored, pol.TagHeaderSlice())
	}

	// created is when the origin generated the representation, not when Jul
	// received it: RFC 9111 §4.2.3 corrected initial age. Without it a response
	// that spent time in an upstream cache would be served for its full TTL
	// again here, and the Age header Jul reports would understate its real age.
	created := now.Add(-initialAge(h, now))
	if !hasHeaderField(stored, "Date") {
		// RFC 9110 §6.6.1: a caching recipient with a clock MUST append a Date
		// header field with the time the message was received when one is absent.
		stored.Set("Date", now.UTC().Format(http.TimeFormat))
	}

	var copiedBody []byte
	if !streamBacked {
		copiedBody = append([]byte(nil), body...)
	}

	e := &Entry{
		Status:                 status,
		Header:                 stored,
		Body:                   copiedBody,
		CreatedAt:              created,
		ExpiresAt:              created.Add(ttl),
		StaleUntil:             created.Add(ttl + swr),
		ETag:                   h.Get("ETag"),
		LastModified:           h.Get("Last-Modified"),
		RequiresValidation:     p.NoCache,
		MustRevalidate:         p.revalidationRequired(),
		SharedAuthReuse:        p.sharedAuthReuse(),
		StaleIfError:           p.SIE,
		HasStaleIfError:        p.HasSIE,
		Tags:                   parsedTags,
		ingestedTagHeaderCount: pol.TagHeaderCount,
		ingestedTagHeaders:     pol.TagHeaders,
		tagPolicyTracked:       true,
		RouteScope:             pol.RouteScope,
		RouteEpoch:             pol.RouteEpoch,
		BypassDigest:           bypassPolicyDigest(pol),
		RouteConfigDigest:      routeConfigDigest(pol),
	}
	if vary := varyFields(h); len(vary) > 0 {
		for _, name := range vary {
			if name == "*" {
				c.recordDecision(r, "vary_star")
				// Vary: * means the response is not reusable for any other
				// request; do not store it.
				return nil
			}
		}
		e.Vary = vary
		e.VaryValues = make(map[string]string, len(vary))
		for _, name := range vary {
			e.VaryValues[name] = varyRequestValue(r.Header, name)
		}
	}
	e.Evidence = c.entryEvidenceForRequest(r, status, h, p, pol, now, ttl, swr)
	return e
}

// initialAge is RFC 9111 §4.2.3 corrected initial age, clamped to be
// non-negative. A clock skewed the other way (a Date in the future, an Age
// larger than the response has existed) must not make an entry look younger
// than the moment it arrived.
func initialAge(h http.Header, now time.Time) time.Duration {
	var apparent time.Duration
	for _, value := range h.Values("Date") {
		if d, err := http.ParseTime(value); err == nil && now.Sub(d) > apparent {
			apparent = now.Sub(d)
		}
	}
	age := apparent
	if value := parseAge(h.Values("Age")); value > age {
		age = value
	}
	return age
}

// serve writes a cached entry to the client, honoring conditional requests.
// For disk-backed entries it acquires a reader lease before committing headers
// and streams the body in fixed 32 KiB chunks without loading the whole object
// into memory.
func (c *Cache) serve(w http.ResponseWriter, r *http.Request, e *Entry, state string, now time.Time) bool {
	handled, _ := c.serveWithOutcome(w, r, e, state, now)
	return handled
}

func (c *Cache) serveWithOutcome(w http.ResponseWriter, r *http.Request, e *Entry, state string, now time.Time) (handled, reused bool) {
	modified := !notModified(r, e)
	var bodyReader BodyReader
	if modified && r.Method != http.MethodHead && e.diskBody != nil {
		var err error
		bodyReader, err = e.OpenBody()
		if err != nil {
			c.recordDecision(r, "disk_read_failed")
			return false, false
		}
		defer func() { _ = bodyReader.Close() }()
	}
	if !middleware.AdmitDownloadDeliveryGET(w, r) {
		return true, false
	}

	age := int(now.Sub(e.CreatedAt).Seconds())
	if age < 0 {
		age = 0
	}
	// Every successful reuse path, including conditional and range responses,
	// passes here after acquiring any required disk reader.
	c.recordReuseDecision(r, e, state)

	if modified && r.Method == http.MethodGet && e.Status == http.StatusOK {
		if spec, isRange := rangeSpecFromRequest(r); isRange {
			if e.BodyLen() == 0 {
				// RFC 9110 §14.1.2 & §14.2: a zero-length representation has no
				// addressable byte offsets (and a non-zero suffix-length such as
				// bytes=-1 is satisfiable with 0 bytes, which cannot be formatted
				// as a valid byte-range-resp first-last/0). Ignore Range for an
				// empty representation and serve the complete 0-byte 200 OK.
				c.observeRange(rangeOutcomeHit)
			} else if hasHeaderField(r.Header, "If-Range") && !ifRangeMatches(r, e) {
				c.observeRange(rangeOutcomeIfRangeFull)
			} else {
				c.serveRangeResponse(w, r, e, spec, bodyReader, state, age)
				return true, true
			}
		}
	}

	h := w.Header()
	// Set on the first value, Add on the rest: a stored multi-value field is
	// still reproduced in full, but a stored field cannot stack beside a value
	// an outer layer already put on this same map before serve ran. The
	// entry-side rule in cacheWriter.WriteHeader already keeps a pre-set field
	// like X-Request-ID out of e.Header entirely (#332); this is the second,
	// independent half — belt and braces, not a substitute for it.
	for k, vs := range e.Header {
		for i, v := range vs {
			if i == 0 {
				h.Set(k, v)
			} else {
				h.Add(k, v)
			}
		}
	}
	if pol := c.Policy(); pol.StripTagHeaders && pol.TagHeaderCount > 0 {
		stripConfiguredTagHeaders(h, pol.TagHeaderSlice())
	}
	h.Set("Age", strconv.Itoa(age))
	h.Set("X-Cache", state)

	if !modified {
		w.WriteHeader(http.StatusNotModified)
		return true, true
	}
	w.WriteHeader(e.Status)
	if r.Method != http.MethodHead {
		if bodyReader != nil {
			_, _ = copyWithPooledBuffer(w, bodyReader)
		} else {
			_, _ = respwriter.WriteBufferedBody(w, r, e.Body)
		}
	}
	return true, true
}

// freshness decides whether a response is cacheable and for how long.
//
// TTL precedence is s-maxage → max-age → Expires → [cache] default_ttl. The
// first explicit directive wins; a directive present with an unusable argument
// resolves to zero, which makes the response uncacheable rather than silently
// falling through to a longer lifetime.
func (c *Cache) freshness(status int, h http.Header, p responsePolicy, now time.Time) (ttl, swr time.Duration, ok bool) {
	return c.freshnessWithPolicy(status, h, p, now, c.Policy())
}

func (c *Cache) freshnessWithPolicy(status int, h http.Header, p responsePolicy, now time.Time, pol CachePolicy) (ttl, swr time.Duration, ok bool) {
	ttl, swr, _, ok = c.freshnessDecision(status, h, p, now, pol)
	return ttl, swr, ok
}

func (c *Cache) freshnessDecision(status int, h http.Header, p responsePolicy, now time.Time, pol CachePolicy) (ttl, swr time.Duration, source string, ok bool) {
	if !cacheableStatus[status] {
		return 0, 0, "", false
	}
	if len(h.Values("ETag")) > 1 || len(h.Values("Last-Modified")) > 1 {
		// Validators are singleton fields. Selecting the first of conflicting
		// values could validate a different representation on a later 304.
		return 0, 0, "", false
	}
	if p.NoStore {
		return 0, 0, "", false
	}
	if p.Private {
		// Jul is a shared cache; a private response belongs to one user agent.
		return 0, 0, "", false
	}
	if hasHeaderField(h, "Set-Cookie") {
		// Conservative shared-cache rule: a Set-Cookie is per-client state, and
		// replaying it to another client is a session-fixation vector. Origins
		// that genuinely want a cookie-bearing response shared must say so with
		// an explicit directive, which Jul does not currently honor for this
		// case (recorded as a limitation in docs/cache.md).
		return 0, 0, "", false
	}

	source = "gateway_fallback"
	if pol.HasRouteDefaultTTL {
		source = "route_default_ttl"
	}
	ttl = pol.DefaultTTL
	switch {
	case p.HasSMaxAge:
		ttl = p.SMaxAge
		source = "origin_s_maxage"
	case p.HasMaxAge:
		ttl = p.MaxAge
		source = "origin_max_age"
	case !p.Targeted:
		if expires := h.Values("Expires"); len(expires) > 0 {
			if len(expires) != 1 {
				return 0, 0, "", false
			}
			expiry, valid := parseCacheDate(expires[0], now)
			if !valid {
				return 0, 0, "", false
			}
			// Expires is absolute, so it is measured against the origin's own
			// Date when there is one; using Jul's clock instead would fold
			// clock skew into the lifetime.
			base := now
			foundDate := false
			for _, value := range h.Values("Date") {
				if d, err := http.ParseTime(value); err == nil && (!foundDate || d.After(base)) {
					base, foundDate = d, true
				}
			}
			ttl = expiry.Sub(base)
			source = "origin_expires"
		}
	}
	if pol.HasMaxTTL && ttl > pol.MaxTTL {
		ttl = pol.MaxTTL
		source = "route_max_ttl_cap"
	}
	if ttl <= 0 && !p.NoCache {
		return 0, 0, "", false
	}

	if p.NoCache {
		if pol.HasMaxTTL && pol.MaxTTL <= 0 {
			return 0, 0, "", false
		}
		// A no-cache response is storable, and its stored copy is still worth
		// keeping even with no usable lifetime: every reuse revalidates, and a
		// 304 then saves the body. Give it the configured default so it is
		// retained and aged like anything else.
		if ttl <= 0 {
			ttl = pol.DefaultTTL
			if pol.HasRouteDefaultTTL {
				source = "route_default_ttl_no_cache"
			} else {
				source = "gateway_fallback_no_cache"
			}
			if pol.HasMaxTTL && ttl > pol.MaxTTL {
				ttl = pol.MaxTTL
				source = "route_max_ttl_cap"
			}
		}
		if ttl <= 0 {
			return 0, 0, "", false
		}
	}

	swr = pol.StaleWhileRevalidate
	if p.HasSWR {
		swr = p.SWR
	}
	if p.revalidationRequired() || p.NoCache {
		// Neither a must-revalidate response nor a no-cache response may ever be
		// served without contacting the origin, so it has no stale window at all.
		swr = 0
	}
	if p.Targeted {
		source = "targeted_" + source
	}
	return ttl, swr, source, true
}

// staleOnErrorWindow is how long an entry may keep being served after the origin
// failed to revalidate it.
//
// The precedence is the origin's, then Jul's:
//   - must-revalidate/proxy-revalidate forbid stale reuse outright (RFC 9111
//     §5.2.2.2), and neither the global setting nor RFC 5861's stale-if-error
//     may override that explicit prohibition;
//   - an explicit response stale-if-error replaces the global setting, in both
//     directions — a longer window, or an explicit zero that disables it;
//   - Jul's global [cache] stale_if_error is a default for responses that said
//     nothing. It is not permission to serve a no-cache response unvalidated,
//     so a no-cache entry gets a window only when the origin asked for one.
func (c *Cache) staleOnErrorWindow(e *Entry) time.Duration {
	return c.staleOnErrorWindowWithPolicy(e, c.Policy())
}

func (c *Cache) staleOnErrorWindowWithPolicy(e *Entry, pol CachePolicy) time.Duration {
	if e.MustRevalidate {
		return 0
	}
	if e.HasStaleIfError {
		return e.StaleIfError
	}
	if e.RequiresValidation {
		return 0
	}
	return pol.StaleIfError
}
