// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"jul/internal/admin"
	"jul/internal/agenttraffic"
	"jul/internal/auth"
	"jul/internal/backendtls"
	"jul/internal/cache"
	"jul/internal/clientaddr"
	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/egress"
	"jul/internal/handler"
	"jul/internal/inspection"
	"jul/internal/middleware"
	"jul/internal/observability"
	"jul/internal/plugins"
	"jul/internal/router"
	"jul/internal/server"
	"jul/internal/upstream"
	"jul/internal/versionid"
	"jul/internal/waf"
)

// newFirewall is waf.New, indirected so tests can count compilations.
var newFirewall = waf.New

// newAuthenticator is auth.New, indirected so tests can observe per-location
// credential loading boundaries.
var newAuthenticator = auth.New

// HandlerFactory holds the process-lifetime dependencies for the per-reload
// handler-tree builder. All fields are set once at startup and read on every
// reload; the factory itself is safe for concurrent use via its internal mutex.
//
// Create a HandlerFactory after all process-lifetime resources are initialised
// and pass Build to server.New and app.Preflight. Extracting the per-reload
// build logic here makes it unit-testable without a full process boot (ADR-0007).
type HandlerFactory struct {
	Log           *slog.Logger
	Metrics       *observability.Metrics
	Cache         *cache.Cache // nil when caching is disabled
	AccessLogTail *observability.LogTail
	RLStore       *middleware.RateLimiterStore
	Egress        *egress.Manager
	// EgressDial is the legacy injection seam used by focused factory tests.
	// Production sets Egress and never reads this field; when Egress is nil the
	// factory preserves the old caller-supplied dial behavior.
	EgressDial       func(context.Context, string, string) (net.Conn, error)
	PoolReg          *upstream.Registry
	PluginMgr        *plugins.Manager
	GenRes           *GenerationResources
	RT               *Runtime                // Tracer.Middleware, ACME
	Inspection       *inspection.Governor    // process-owned; shared by the plugin and WAF request paths
	Versions         *versionid.Context      // private effective-version context (#649)
	WAFInvestigation *waf.InvestigationStore // bounded WAF transaction investigation buffer (#632)
	wafVerification  *waf.VerificationStore
	QuotaRuntime     *quotaRuntime           // process-owned admission state for named application quotas
	AdmissionRuntime *admissionRuntime       // process-owned early-attempt and reserved-slot state
	DownloadBudget   *downloadbudget.Manager // process-owned response-byte budget and transition fence
	UploadBudget     *downloadbudget.Manager // independent process-owned request-body budget
	DownloadSubpools *downloadbudget.SubpoolManager
	UploadSubpools   *downloadbudget.SubpoolManager
	wrapPacingBudget func(*http.Request, downloadbudget.PacingBudget) downloadbudget.PacingBudget

	mu sync.Mutex // serialises every build (startup, reload, preflight)

	// genCounter assigns monotonically increasing IDs to handler generations.
	// It is used to tag generation-scoped resources (redaction, pool snapshots)
	// so the server can retire them safely.
	genCounter atomic.Uint64

	// moduleMu guards the published generation's plugin module identities and
	// the identity changes of the latest publish (#429). It is separate from mu
	// so the no-op proof never waits on a build.
	moduleMu      sync.Mutex
	liveModules   map[string]plugins.ModuleIdentity
	liveResponse  map[string]bool
	moduleChanges moduleChangeRecord
	// liveWAF is the serving generation's compiled WAF policy (#440), also
	// guarded by moduleMu.
	liveWAF               *admin.WAFEffectivePolicy
	liveWAFAssetGen       uint64
	wafDigests            wafDigestRecord
	inspectionReq         inspectionRequirementRecord
	liveGlobalPolicySHA   string
	liveGlobalAssets      []waf.ExternalAssetRecord
	liveOverridePolicySHA map[string]string
	liveOverrideExtSHA    map[string]string
	liveOverrideAssets    map[string][]waf.ExternalAssetRecord
	lastWAFEval           *waf.WAFEvaluationReport
	lastWAFEvalByScope    map[string]*waf.WAFEvaluationReport
	liveRawConfig         *config.Config
	liveConfig            *config.Config
	livePluginSet         *plugins.Set
	servingSnapshot       func() server.LiveSnapshot
	servingRawConfig      func(uint64) *config.Config
	onBeforeEvalCommit    func(scope string)
	auditHealth           func() (uint64, bool, bool)
	refreshPosture        func()
	lastCutover           []cache.InvalidateResult
	lastCutoverErr        error
	lastCutoverGen        uint64
}

// SetAuditHealthSource wires the admin audit sink health callback into the
// factory so /metrics scrapes refresh jul_security_evidence_state{producer="audit_sink"}
// without requiring posture API reads (#633, #628-B).
func (f *HandlerFactory) SetAuditHealthSource(fn func() (uint64, bool, bool)) {
	if f == nil {
		return
	}
	f.moduleMu.Lock()
	f.auditHealth = fn
	f.moduleMu.Unlock()
}

// SetSecurityPostureSource reuses the admin posture evaluator for scrape-driven
// findings, including persisted drift and live-generation state (#633, #628-B).
func (f *HandlerFactory) SetSecurityPostureSource(fn func()) {
	if f == nil {
		return
	}
	f.moduleMu.Lock()
	f.refreshPosture = fn
	f.moduleMu.Unlock()
}

// LastCacheCutover returns the results and any error from the most recent
// route/backend cutover invalidation executed at Publish (#624 / CACHE-OPS-04).
func (f *HandlerFactory) LastCacheCutover() ([]cache.InvalidateResult, error) {
	f.moduleMu.Lock()
	defer f.moduleMu.Unlock()
	return append([]cache.InvalidateResult(nil), f.lastCutover...), f.lastCutoverErr
}

func (f *HandlerFactory) recordCacheCutover(genID uint64, results []cache.InvalidateResult, err error) {
	f.moduleMu.Lock()
	f.lastCutover = append([]cache.InvalidateResult(nil), results...)
	f.lastCutoverErr = err
	f.lastCutoverGen = genID
	f.moduleMu.Unlock()
}

type wafDigestRecord struct {
	genID  uint64
	global string
	byLoc  map[[2]int]string
}

type moduleChangeRecord struct {
	genID   uint64
	changes []server.PluginModuleChange
}

// publishPluginModules records the identities of a generation that just
// became live, and what changed relative to its predecessor.
func (f *HandlerFactory) publishPluginModules(genID uint64, next map[string]plugins.ModuleIdentity) {
	f.moduleMu.Lock()
	defer f.moduleMu.Unlock()
	changes := diffPluginModules(f.liveModules, next)
	f.liveModules = next
	f.moduleChanges = moduleChangeRecord{genID: genID, changes: changes}
	for _, c := range changes {
		if f.Log != nil {
			f.Log.Info("plugin module identity changed", "plugin", c.Name, "previous", c.Before, "digest", c.After)
		}
	}
}

// publishPluginPhases records which serving plugins can subscribe to the
// jul-abi/v2 response phase.
func (f *HandlerFactory) publishPluginPhases(next map[string]bool) {
	f.moduleMu.Lock()
	defer f.moduleMu.Unlock()
	f.liveResponse = next
}

// PluginResponsePhases reports, per serving plugin, whether its module can
// subscribe to the jul-abi/v2 response phase.
func (f *HandlerFactory) PluginResponsePhases() map[string]bool {
	f.moduleMu.Lock()
	defer f.moduleMu.Unlock()
	out := make(map[string]bool, len(f.liveResponse))
	for name, ok := range f.liveResponse {
		out[name] = ok
	}
	return out
}

func diffPluginModules(prev, next map[string]plugins.ModuleIdentity) []server.PluginModuleChange {
	names := make([]string, 0, len(prev)+len(next))
	for name := range prev {
		names = append(names, name)
	}
	for name := range next {
		if _, ok := prev[name]; !ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var changes []server.PluginModuleChange
	for _, name := range names {
		before, after := prev[name].Digest, next[name].Digest
		if before != after {
			changes = append(changes, server.PluginModuleChange{Name: name, Before: before, After: after})
		}
	}
	return changes
}

// PluginModuleChanges returns, once, the module identity changes published by
// generation genID.
func (f *HandlerFactory) PluginModuleChanges(genID uint64) []server.PluginModuleChange {
	f.moduleMu.Lock()
	defer f.moduleMu.Unlock()
	if f.moduleChanges.genID != genID {
		return nil
	}
	changes := f.moduleChanges.changes
	f.moduleChanges = moduleChangeRecord{}
	return changes
}

// PluginModules returns the content identities of the serving plugin set.
func (f *HandlerFactory) PluginModules() map[string]plugins.ModuleIdentity {
	f.moduleMu.Lock()
	defer f.moduleMu.Unlock()
	out := make(map[string]plugins.ModuleIdentity, len(f.liveModules))
	for name, id := range f.liveModules {
		out[name] = id
	}
	return out
}

func cachePluginModuleDigests(modules map[string]plugins.ModuleIdentity) map[string]string {
	out := make(map[string]string, len(modules))
	for name, id := range modules {
		out[name] = id.Digest
	}
	return out
}

// PluginModulesUnchanged proves that cfg's plugin modules resolve to exactly
// the bytes the serving generation compiled, for the semantic no-op check.
func (f *HandlerFactory) PluginModulesUnchanged(cfg map[string]config.PluginConfig) bool {
	return plugins.SameModules(f.PluginModules(), cfg)
}

// Build rebuilds the per-listen-address handler tree from c. It is used for
// preflight (dry-run) validation by Preflight.Apply. When commit is false the
// staged generation is aborted before returning and the live serving state is
// unchanged. When commit is true the generation is committed inline (legacy
// live path). For the three-phase live-reload path use Prepare instead.
//
// c is expected to be the secret-expanded effective configuration; Build does
// not resolve secrets again (R7-05).
func (f *HandlerFactory) Build(ctx context.Context, c *config.Config, commit bool) (map[string]http.Handler, func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	upstreams := IndexUpstreams(c.Upstreams)
	candidateEgress, egressChanged, err := f.prepareEgress(c)
	if err != nil {
		return nil, nil, err
	}
	gen := f.GenRes.Begin()
	gen.egressChanged = egressChanged
	f.stageEgress(candidateEgress)
	if f.Cache != nil {
		f.Cache.BeginRouteCandidate()
	}
	committed := false
	defer func() {
		gen.Abort()
		if !committed {
			if f.Cache != nil {
				f.Cache.DiscardPendingRouteHandlers()
			}
			if egressChanged && candidateEgress != nil {
				candidateEgress.CloseIdleConnections()
			}
		}
	}()

	handlers, err := f.buildHandlers(ctx, c, gen, upstreams, candidateEgress)
	if err != nil {
		return nil, nil, err
	}
	var retirePrev func()
	if commit {
		if gen.borrowedPluginSet {
			return nil, nil, fmt.Errorf("cannot publish handler generation with borrowed plugins")
		}
		gen.SetPublishedGeneration(1)
		retireHandlers := gen.Commit()
		f.livePluginSet = gen.pluginSet
		if f.Cache != nil {
			commitErr := f.Cache.CommitRoutePoliciesWithCutover(gen.cacheRoutePolicies, config.CacheCutoverMode(ctx))
			f.recordCacheCutover(0, nil, commitErr)
			if f.liveConfig != nil {
				results, cutoverErr := f.Cache.ExecuteRouteCutover(ctx, f.liveConfig, c, config.CacheCutoverMode(ctx), cache.CutoverModuleIdentities{Before: cachePluginModuleDigests(f.PluginModules()), After: cachePluginModuleDigests(gen.pluginModules)})
				f.recordCacheCutover(0, results, errors.Join(commitErr, cutoverErr))
				if cutoverErr != nil && f.Log != nil {
					f.Log.Warn("cache cutover invalidation degraded after publish", "error", cutoverErr)
				}
			}
		}
		rawCfg := config.RawConfigFromContext(ctx, c)
		f.moduleMu.Lock()
		f.liveRawConfig = rawCfg
		f.liveConfig = c
		f.moduleMu.Unlock()
		var retiredEgress *egress.Generation
		if egressChanged && f.Egress != nil {
			retiredEgress = f.Egress.Publish(candidateEgress)
		}
		f.PoolReg.Activate()
		committed = true
		f.publishPluginModules(0, gen.pluginModules)
		f.publishPluginPhases(gen.pluginResponse)
		f.publishWAFDigests(0, gen.wafGlobalDigest, gen.wafDigestByLoc)
		f.publishInspectionRequirement(0, gen.inspectionReq)
		f.publishWAFAssets(0, gen.wafGlobalPolicyRaw, gen.wafGlobalAssets, gen.wafOverridePolicyRaw, gen.wafOverrideExtRaw, gen.wafOverrideAssets)
		f.publishWAF(0, gen.wafPolicy, gen.wafActiveCounts, c)
		retirePrev = combineRetirement(retireHandlers, retiredEgress)
	}
	return handlers, retirePrev, nil
}

// Prepare stages a new handler generation for cfg without committing it. The
// returned commitFn promotes the staged resources (upstream pools, closers) to
// live, captures the generation-scoped pool snapshots from the now-live
// registry, and returns a retire callback for the previous generation. The
// returned abortFn discards staged resources, leaving the live generation
// untouched. The returned genID is the unique identifier for this generation,
// used by the server to retire its redaction entry. The factory does not
// return a redact.State: the caller resolves secrets exactly once into a
// config.Candidate and installs its redaction state at the publish boundary
// (R7-05, R9-01).
// Exactly one of commitFn or abortFn must be called; both release the factory
// mutex so no concurrent build can start while a staged generation is pending.
func (f *HandlerFactory) Prepare(ctx context.Context, c *config.Config) (handlers map[string]http.Handler, genID uint64, commitFn func() (upstream.SnapshotMap, func()), abortFn func(), err error) {
	f.mu.Lock()
	// Mutex is NOT deferred here: it is released by commitFn or abortFn.

	upstreams := IndexUpstreams(c.Upstreams)
	candidateEgress, egressChanged, prepErr := f.prepareEgress(c)
	if prepErr != nil {
		f.mu.Unlock()
		return nil, 0, nil, nil, prepErr
	}
	gen := f.GenRes.Begin()
	gen.egressChanged = egressChanged
	f.stageEgress(candidateEgress)
	if f.Cache != nil {
		f.Cache.BeginRouteCandidate()
	}

	handlers, err = f.buildHandlers(ctx, c, gen, upstreams, candidateEgress)
	if err != nil {
		gen.Abort()
		if f.Cache != nil {
			f.Cache.DiscardPendingRouteHandlers()
		}
		if egressChanged && candidateEgress != nil {
			candidateEgress.CloseIdleConnections()
		}
		f.mu.Unlock()
		return nil, 0, nil, nil, err
	}

	usedUpstreamKeys := upstreamKeysUsed(c, upstreams)
	var commitMetricLabels func()
	if f.Metrics != nil {
		commitMetricLabels = f.Metrics.PrepareHTTPLabelInventory(c.Servers)
	}
	genID = f.genCounter.Add(1)
	var commitTriage func()
	if f.Metrics != nil {
		commitTriage = f.Metrics.PrepareHTTPTriage(genID, c.Servers, usedUpstreamKeys)
	}
	gen.SetPublishedGeneration(genID)
	f.moduleMu.Lock()
	previousInspectionReq := f.inspectionReq
	f.moduleMu.Unlock()
	f.publishInspectionRequirement(genID, gen.inspectionReq)

	var poolCutover func(upstream.SnapshotMap, func())
	handoff := server.RegisterHandlerCutover(ctx, func(snapshots upstream.SnapshotMap, publish func()) {
		if poolCutover == nil {
			publish()
			return
		}
		defer f.mu.Unlock()
		poolCutover(snapshots, publish)
	})
	committed := false
	commitFn = func() (upstream.SnapshotMap, func()) {
		if committed {
			return nil, func() {}
		}
		if gen.borrowedPluginSet {
			panic("cannot publish handler generation with borrowed plugins")
		}
		committed = true
		var commitPools func()
		if handoff {
			commitPools = func() { poolCutover = f.PoolReg.CommitForPublication() }
		}
		retireHandlers := gen.commit(commitPools)
		f.livePluginSet = gen.pluginSet
		if f.Cache != nil {
			commitErr := f.Cache.CommitRoutePoliciesWithCutover(gen.cacheRoutePolicies, config.CacheCutoverMode(ctx))
			f.recordCacheCutover(genID, nil, commitErr)
			if f.liveConfig != nil {
				results, cutoverErr := f.Cache.ExecuteRouteCutover(context.Background(), f.liveConfig, c, config.CacheCutoverMode(ctx), cache.CutoverModuleIdentities{Before: cachePluginModuleDigests(f.PluginModules()), After: cachePluginModuleDigests(gen.pluginModules)})
				f.recordCacheCutover(genID, results, errors.Join(commitErr, cutoverErr))
				if cutoverErr != nil && f.Log != nil {
					f.Log.Warn("cache cutover invalidation degraded after publish", "error", cutoverErr)
				}
			}
		}
		rawCfg := config.RawConfigFromContext(ctx, c)
		f.moduleMu.Lock()
		f.liveRawConfig = rawCfg
		f.liveConfig = c
		f.moduleMu.Unlock()
		var retiredEgress *egress.Generation
		if egressChanged && f.Egress != nil {
			retiredEgress = f.Egress.Publish(candidateEgress)
		}
		// Snapshots must be captured AFTER pools commit so the generation
		// carries the backend view of the configuration it represents (R8-01).
		snapshots := f.PoolReg.SnapshotPools(usedUpstreamKeys)
		// Background workers start only after Commit so a build that aborts
		// does not trigger discovery/health side effects for a candidate that
		// never goes live (R9-07).
		f.PoolReg.Activate()
		f.publishPluginModules(genID, gen.pluginModules)
		f.publishPluginPhases(gen.pluginResponse)
		f.publishWAFDigests(genID, gen.wafGlobalDigest, gen.wafDigestByLoc)
		f.publishWAFAssets(genID, gen.wafGlobalPolicyRaw, gen.wafGlobalAssets, gen.wafOverridePolicyRaw, gen.wafOverrideExtRaw, gen.wafOverrideAssets)
		f.publishWAF(genID, gen.wafPolicy, gen.wafActiveCounts, c)
		if commitMetricLabels != nil {
			commitMetricLabels()
			commitTriage()
			f.Metrics.SetHostLabel(c.Observability.Metrics.HostLabel)
		}
		if poolCutover == nil {
			f.mu.Unlock()
		}
		return snapshots, combineRetirement(retireHandlers, retiredEgress)
	}
	abortFn = func() {
		if committed {
			return
		}
		committed = true
		gen.Abort()
		if f.Cache != nil {
			f.Cache.DiscardPendingRouteHandlers()
		}
		if egressChanged && candidateEgress != nil {
			candidateEgress.CloseIdleConnections()
		}
		f.moduleMu.Lock()
		f.inspectionReq = previousInspectionReq
		f.moduleMu.Unlock()
		f.mu.Unlock()
	}
	return handlers, genID, commitFn, abortFn, nil
}

func (f *HandlerFactory) prepareEgress(c *config.Config) (*egress.Generation, bool, error) {
	if f.Egress == nil {
		return nil, false, nil
	}
	generation, changed, err := f.Egress.Prepare(c.Egress)
	if err != nil {
		return nil, false, fmt.Errorf("egress: %w", err)
	}
	return generation, changed, nil
}

func (f *HandlerFactory) stageEgress(generation *egress.Generation) {
	if f.PoolReg == nil {
		return
	}
	if generation == nil {
		f.PoolReg.SetEgressGeneration(0, nil)
		return
	}
	var dial upstream.DialFunc
	if generation.Enabled() {
		base := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
		dial = generation.For(egress.SubsystemDiscovery).DialContext(base)
	}
	f.PoolReg.SetEgressGeneration(generation.ID(), dial)
}

func combineRetirement(retireHandlers func(), retiredEgress *egress.Generation) func() {
	if retireHandlers == nil && retiredEgress == nil {
		return nil
	}
	return func() {
		if retireHandlers != nil {
			retireHandlers()
		}
		if retiredEgress != nil {
			retiredEgress.CloseIdleConnections()
		}
	}
}

// buildHandlers constructs the per-listen-address handler tree from c, staging
// all closeable resources (plugin runtimes, static-file roots, gRPC connections)
// into gen. It neither commits nor aborts gen; resource lifecycle is the
// caller's responsibility. upstreams must be IndexUpstreams(c.Upstreams).
func (f *HandlerFactory) buildHandlers(ctx context.Context, c *config.Config, gen *Generation, upstreams map[string]config.UpstreamConfig, egressGeneration *egress.Generation) (map[string]http.Handler, error) {

	// Check context before starting a potentially slow plugin compilation.
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("build aborted before plugin compilation: %w", err)
	}

	// Build this generation's candidate access-log sink set (#98): the file
	// and syslog resources are validated and opened here, staged for
	// generational teardown so the previous generation's sinks close only
	// after its in-flight requests drain, and never touched again once this
	// generation retires. The permanent Console LogTail is not part of this
	// candidate build — it is process-lifetime and is appended below, exactly
	// once per generation, without being closed or recreated.
	accessSinks, accessClosers, err := observability.BuildAccessSinksContext(ctx, c.Observability.AccessLog, f.Log)
	if err != nil {
		return nil, fmt.Errorf("access_log: %w", err)
	}
	for _, cl := range accessClosers {
		gen.Stage(cl)
	}
	if c.Observability.AccessLog.IsEnabled() && f.AccessLogTail != nil {
		accessSinks = append(accessSinks, f.AccessLogTail)
	}
	var accessSet *middleware.AccessSinkSet
	if len(accessSinks) > 0 {
		accessSet = middleware.NewAccessSinkSet(accessSinks...)
	}

	var agentClient *http.Client
	if egressGeneration != nil && egressGeneration.Enabled() && len(c.AgentTraffic) != 0 {
		agentClient = egressGeneration.For(egress.SubsystemAgentTraffic).Client(4 * time.Second)
	}
	agentManager, err := agenttraffic.New(c.AgentTraffic, agentClient, f.Metrics.ObserveAgentTrafficSource)
	if err != nil {
		return nil, err
	}
	gen.publishAgentHealth = func() { f.Metrics.SetAgentTrafficHealth(agentManager.SourceHealth) }
	if agentManager != nil {
		if !gen.egressChanged {
			agentManager.CarryForward(gen.parent.liveAgentTraffic)
		}
		gen.agentTraffic = agentManager
		gen.Stage(agentManager)
	}

	// Build this generation's WASM plugin set. A lean build (or a malformed
	// module) fails here, rejecting the reload. The set owns per-plugin wazero
	// runtimes; register it for generational teardown so the previous set is
	// closed only after the new handlers are live.
	var pluginEgressWrap func(plugins.DialFunc) plugins.DialFunc
	if egressGeneration != nil && egressGeneration.Enabled() {
		pluginEgressWrap = egressGeneration.For(egress.SubsystemPlugin).DialContextWith
	}
	var pluginSet *plugins.Set
	if server.PacingTuningProof(ctx) && len(c.Plugins) != 0 && f.livePluginSet != nil && f.liveConfig != nil &&
		reflect.DeepEqual(f.liveConfig.Plugins, c.Plugins) && !gen.egressChanged &&
		f.PluginModulesUnchanged(c.Plugins) {
		pluginSet = f.livePluginSet
		gen.borrowedPluginSet = true
		server.MarkPacingTuningBorrowed(ctx)
	} else {
		pluginSet, err = f.PluginMgr.BuildWithEgress(ctx, c.Plugins, pluginEgressWrap)
		if err != nil {
			return nil, fmt.Errorf("plugins: %w", err)
		}
		gen.Stage(pluginSet)
	}
	gen.pluginSet = pluginSet
	gen.pluginModules = pluginSet.Identities()
	compiledPluginDigests := cachePluginModuleDigests(gen.pluginModules)
	gen.pluginResponse = make(map[string]bool, len(c.Plugins))
	for name := range c.Plugins {
		gen.pluginResponse[name] = pluginSet.ResponsePoint(name) != nil
	}

	// Check context after plugin compilation — the most expensive step.
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("build aborted after plugin compilation: %w", err)
	}

	totalCachedLocs := 0
	cacheScopes := make(map[string]string)
	for i := range c.Servers {
		scopes := cache.RouteScopes(c.Servers[i])
		for j := range c.Servers[i].Locations {
			if c.Servers[i].Locations[j].Cache && !c.Servers[i].Locations[j].Withdrawn {
				totalCachedLocs++
				srv, loc := c.Servers[i], c.Servers[i].Locations[j]
				cacheScopes[LocationScope(srv, loc)] = scopes[j]
			}
		}
	}

	withCache := func(srv config.ServerConfig, loc config.LocationConfig, h http.Handler, action string) http.Handler {
		if !loc.Cache || loc.Withdrawn || f.Cache == nil {
			return h
		}
		scope := cacheScopes[LocationScope(srv, loc)]
		multiOverlap := totalCachedLocs > 1 || loc.Match.HasPredicates()
		rc := cache.CompileRouteCacheConfig(scope, multiOverlap, loc.CachePolicy).
			WithMatcher(loc, f.Versions).
			WithBackendCutover(c, srv, loc, f.Versions, compiledPluginDigests).
			WithListen(srv.Listen)
		rc.Epoch = f.Cache.CurrentRouteEpoch(scope)
		switch action {
		case router.ActionProxy:
			names, complete := handler.ProxyTransformedRequestHeaders(loc, cache.MaxProxyVaryNames)
			if loc.AgentTraffic != "" {
				names = append(names, config.AgentClassHeader)
			}
			rc = rc.WithProxyVaryGuard(names, complete)
		case router.ActionFastCGI:
			names, prefixes, complete := handler.CGITransformedRequestHeaders(loc, cache.MaxProxyVaryNames)
			rc = rc.WithCGIVaryGuard(names, prefixes, complete)
		default:
			rc = rc.WithProxyVaryGuard(nil, true)
		}
		gen.cacheRoutePolicies = append(gen.cacheRoutePolicies, rc)
		return f.Cache.HandlerForRoute(h, rc)
	}

	// Static locations may serve precompressed .br/.gz sidecars when the
	// compression feature has precompressed enabled.
	var staticOpts handler.StaticOptions
	if c.Compression.IsEnabled() && c.Compression.Precompressed {
		staticOpts.Precompressed = true
		staticOpts.Encoders = c.Compression.Encoders
	}

	recordHandlerInput := func(h http.Handler, reloadRouteID string, loc config.LocationConfig) error {
		source, ok := h.(interface {
			ReloadInputIdentity() (string, *x509.CertPool)
		})
		if !ok {
			return fmt.Errorf("handler reload input identity unavailable")
		}
		identity, roots := source.ReloadInputIdentity()
		if identity == "" {
			return fmt.Errorf("handler reload input identity unavailable")
		}
		var withoutName string
		if tlsSource, ok := h.(interface{ ReloadTLSWithoutName() string }); ok {
			withoutName = tlsSource.ReloadTLSWithoutName()
		}
		loaded := server.LoadedHandlerInput{RouteID: reloadRouteID, Identity: identity, RootCAs: roots, TLSWithoutName: withoutName}
		if source, ok := h.(interface {
			FallbackReloadInputIdentity() (string, *x509.CertPool)
		}); ok {
			loaded.FallbackTLSIdentity, loaded.FallbackRootCAs = source.FallbackReloadInputIdentity()
		}
		if tlsSource, ok := h.(interface {
			InstalledBackendTLS() *backendtls.TransportEvidence
		}); ok && loc.RouteID != nil && !loc.Withdrawn {
			loaded.TLSRouteID = *loc.RouteID
			loaded.TLSEvidence = tlsSource.InstalledBackendTLS()
		}
		gen.handlerInputs = append(gen.handlerInputs, loaded)
		return nil
	}

	builders := map[string]router.Builder{
		router.ActionStatic: func(srv config.ServerConfig, loc config.LocationConfig) (http.Handler, error) {
			h, err := handler.NewStaticWithOptions(srv, loc, staticOpts)
			if err != nil {
				return nil, err
			}
			// The static handler holds an os.Root directory handle open for
			// its lifetime; register it for generational teardown so the
			// previous generation's root is closed when this config is
			// replaced (otherwise the FD leaks until GC finalizes it).
			if c, ok := h.(io.Closer); ok {
				gen.Stage(c)
			}
			if gen.staticRoots == nil {
				gen.staticRoots = make(map[string][]os.FileInfo)
			}
			identitySource, ok := h.(interface {
				RootIdentity() (os.FileInfo, error)
			})
			if !ok {
				return nil, fmt.Errorf("static root identity unavailable")
			}
			identity, err := identitySource.RootIdentity()
			if err != nil && f.Log != nil {
				f.Log.Warn("cannot establish static root identity for reload", "error", err)
			}
			gen.staticRoots[loc.Root] = append(gen.staticRoots[loc.Root], identity)
			return h, nil
		},
		router.ActionProxy: func(srv config.ServerConfig, loc config.LocationConfig) (http.Handler, error) {
			// grpc = true forwards native gRPC over end-to-end HTTP/2
			// (trailers preserved, no buffering); otherwise it is a plain
			// HTTP reverse proxy. gRPC passthrough is not cacheable.
			if loc.GRPC {
				h, err := handler.NewGRPCProxy(ctx, srv, loc, upstreams, f.PoolReg, f.Log, f.Metrics.ObserveGRPCProxyStream)
				if err != nil {
					return nil, err
				}
				if c, ok := h.(io.Closer); ok {
					gen.Stage(c)
				}
				if err := recordHandlerInput(h, "", loc); err != nil {
					return nil, err
				}
				return h, nil
			}
			h, err := handler.NewProxy(ctx, srv, loc, upstreams, f.PoolReg, f.Log, f.Metrics.ObserveHTTPDialFailure)
			if err != nil {
				return nil, err
			}
			// The proxy owns an http.Transport with its own connection pool.
			// Staging it means the pool is closed when this generation retires,
			// so a connection established under a superseded backend_tls policy
			// cannot be reused by a later one. Registered before the cache
			// wrapper, which would otherwise hide the io.Closer.
			if c, ok := h.(io.Closer); ok {
				gen.Stage(c)
			}
			routeID := ""
			if loc.BackendTLS != nil && loc.RouteID != nil {
				routeID = *loc.RouteID
			}
			if err := recordHandlerInput(h, routeID, loc); err != nil {
				return nil, err
			}
			primary := withCache(srv, loc, h, router.ActionProxy)
			configured, exists := c.AgentTraffic[loc.AgentTraffic]
			if !exists || configured.Mode != "enforce" {
				return primary, nil
			}
			alternates := make(map[string]http.Handler)
			for _, action := range configured.Actions {
				if action.Alternate == "" {
					continue
				}
				retryOn := []string{}
				alternateLoc := config.LocationConfig{
					ProxyPass: action.Alternate, AgentTraffic: loc.AgentTraffic,
					ProxyConnectTimeout: loc.ProxyConnectTimeout,
					ProxyReadTimeout:    loc.ProxyReadTimeout, ProxySendTimeout: loc.ProxySendTimeout,
					Resilience: &config.LocationResilienceConfig{RetryAttempts: 1, RetryOn: &retryOn},
				}
				alternate, err := handler.NewProxy(ctx, srv, alternateLoc, upstreams, f.PoolReg, f.Log, f.Metrics.ObserveHTTPDialFailure)
				if err != nil {
					return nil, err
				}
				if closer, ok := alternate.(io.Closer); ok {
					gen.Stage(closer)
				}
				alternates[action.Class] = alternate
			}
			return agenttraffic.Alternate(primary, alternates), nil
		},
		router.ActionFastCGI: func(srv config.ServerConfig, loc config.LocationConfig) (http.Handler, error) {
			h, err := handler.NewFastCGI(ctx, srv, loc, upstreams, f.PoolReg, f.Log)
			if err != nil {
				return nil, err
			}
			// The handler wakes its own generation's queued requests when the
			// generation retires, so it is staged like the proxy's transport.
			if c, ok := h.(io.Closer); ok {
				gen.Stage(c)
			}
			return withCache(srv, loc, h, router.ActionFastCGI), nil
		},
		router.ActionGRPCTranscode: func(srv config.ServerConfig, loc config.LocationConfig) (http.Handler, error) {
			h, err := handler.NewGRPCTranscode(ctx, srv, loc, upstreams, f.PoolReg, f.Log, f.Metrics.ObserveGRPCTranscode, f.Metrics.ObserveGRPCTranscodeStreamMsg)
			if err != nil {
				return nil, err
			}
			// The transcoder owns a gRPC client connection; register it for
			// teardown when this configuration is replaced.
			if c, ok := h.(io.Closer); ok {
				gen.Stage(c)
			}
			id := ""
			if loc.RouteID != nil {
				id = *loc.RouteID
			}
			if err := recordHandlerInput(h, id, loc); err != nil {
				return nil, err
			}
			return h, nil
		},
		router.ActionPlugin: func(srv config.ServerConfig, loc config.LocationConfig) (http.Handler, error) {
			h := pluginSet.Handler(loc.Plugin)
			if h == nil {
				return nil, fmt.Errorf("handler plugin %q is not loaded", loc.Plugin)
			}
			return withCache(srv, loc, h, router.ActionPlugin), nil
		},
	}

	// Rate limiting is applied per location: a location's own [rate_limit]
	// overrides the global policy, otherwise the global policy applies. The
	// store persists across reloads, so a stable scope keeps each bucket's
	// state; global-policy locations share one "global" bucket per key while
	// overrides get their own scope.
	//
	// The override scope is the canonical predicate fingerprint (ADR 0018 §14),
	// not the location's coordinates: two same-path routes distinguished only by
	// a predicate are two routes and must not share a bucket. Changing the
	// derivation resets existing buckets once, on upgrade; orphans are evicted by
	// the store's idle TTL.
	locRateLimit := func(srv config.ServerConfig, loc config.LocationConfig) middleware.Middleware {
		rl := c.RateLimit
		scope := "global"
		owner := middleware.RateOwnerGlobal
		routeID := ""
		if loc.RateLimit != nil {
			rl = *loc.RateLimit
			scope = "loc:" + LocationScope(srv, loc)
			owner = middleware.RateOwnerRoute
			if loc.RouteID != nil {
				routeID = *loc.RouteID
			}
		}
		if !rl.Enabled {
			return nil
		}
		kind := RateKeyKind(rl.Key)
		return f.RLStore.ObservedRateLimit(scope, rl.Rate, rl.Burst, owner, routeID, rl.Key, func() {
			f.Metrics.ObserveRateLimited(kind)
		})
	}

	var authDial auth.DialFunc
	if f.Egress == nil {
		authDial = f.EgressDial
	}
	if egressGeneration != nil && egressGeneration.Enabled() {
		base := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
		authDial = egressGeneration.For(egress.SubsystemAuth).DialContext(base)
	}

	// Each declaration owns its authenticator, including duplicate matches.
	authByLocation := make(map[[2]int]*auth.Authenticator)
	gen.basicByLoc = make(map[[2]int][]byte)
	for i := range c.Servers {
		for j := range c.Servers[i].Locations {
			loc := c.Servers[i].Locations[j]
			if loc.Auth == nil {
				continue
			}
			var forwardURL, jwksURL string
			if loc.Auth.ForwardAuth != nil {
				forwardURL = loc.Auth.ForwardAuth.URL
			}
			if loc.Auth.JWT != nil {
				jwksURL = loc.Auth.JWT.JWKSURL
			}
			forwardPool, err := f.authDependencyPool(ctx, forwardURL, upstreams)
			if err != nil {
				return nil, fmt.Errorf("servers[%d].locations[%d]: forward_auth.url: %w", i, j, err)
			}
			jwksPool, err := f.authDependencyPool(ctx, jwksURL, upstreams)
			if err != nil {
				return nil, fmt.Errorf("servers[%d].locations[%d]: jwt.jwks_url: %w", i, j, err)
			}
			a, err := newAuthenticator(ctx, *loc.Auth, auth.Options{
				Logger:      f.Log,
				OnDecision:  f.Metrics.ObserveAuthDecision,
				DialContext: authDial,
				ForwardPool: forwardPool,
				JWKSPool:    jwksPool,
				Principal:   auth.PrincipalOptionsFromConfig(loc.Auth.QuotaPrincipal),
				Observe:     loc.RouteID != nil && *loc.RouteID != "" && !loc.Withdrawn,
			})
			if err != nil {
				return nil, fmt.Errorf("servers[%d].locations[%d]: %w", i, j, err)
			}
			if loc.Auth.Basic != nil {
				if raw := a.BasicFileBytes(); len(raw) > 0 {
					gen.basicByLoc[[2]int{i, j}] = raw
				}
			}
			gen.Stage(a)
			authByLocation[[2]int{i, j}] = a
		}
	}
	authEvidence := make(map[string]server.RouteAuthEvidence)
	locAuth := func(i, j int, loc config.LocationConfig) middleware.Middleware {
		if loc.Auth == nil {
			return nil
		}
		if a := authByLocation[[2]int{i, j}]; a != nil {
			if evidence := a.Evidence(); evidence != nil {
				authEvidence[*loc.RouteID] = server.RouteAuthEvidence{
					Decisions: evidence, EgressGeneration: egressGeneration.ID(),
					EgressEnforced: egressGeneration.Enabled(),
				}
			}
			return a.Wrap
		}
		return nil
	}
	quotaCandidate, err := f.QuotaRuntime.prepare(c, gen)
	if err != nil {
		return nil, err
	}
	gen.quotaCandidate = quotaCandidate
	if quotaCandidate != nil {
		server.RegisterPublishCheck(ctx, func() (func(), error) {
			return quotaCandidate.pauseAndCheckClientAuth(func(addr string) bool {
				return server.ClientAuthChanged(ctx, addr)
			})
		})
	}
	admissionCandidate, err := f.AdmissionRuntime.prepare(c, gen)
	if err != nil {
		return nil, err
	}
	gen.admissionCandidate = admissionCandidate
	if admissionCandidate != nil {
		server.RegisterPublishCheck(ctx, func() (func(), error) {
			return admissionCandidate.pauseAndCheckClientAuth(func(addr string) bool {
				return server.ClientAuthChanged(ctx, addr)
			})
		})
	}

	// Firewalls are built once per reload. The effective policy for a location
	// is its own [waf] override when set, otherwise the global [waf] policy;
	// every inheriting location shares one compiled global engine, so the
	// generation enforces exactly one global rule set (#440). Building here
	// means a rule-compile error (a bad SecLang file or CRS asset) fails the
	// reload with a clear message instead of surfacing per request. In a lean
	// build (no "waf" tag) waf.New is never reached because waf.Check already
	// rejected the configuration at startup.
	rawWAFConfig := config.RawConfigFromContext(ctx, c)
	wafByLocation := make(map[[2]int]*waf.Firewall)
	wafRouteAttrByLocation := make(map[[2]int]waf.RouteAttribution)
	wafReport := newWAFReport(c)
	gen.wafDigestByLoc = make(map[[2]int]string)
	gen.wafOverridePolicyRaw = make(map[string]string)
	gen.wafOverrideExtRaw = make(map[string]string)
	gen.wafOverrideAssets = make(map[string][]waf.ExternalAssetRecord)
	ordinals := computeWAFRouteOrdinals(c)
	invStore := f.wafInvestigationStore()
	var globalFW *waf.Firewall
	for i := range c.Servers {
		for j := range c.Servers[i].Locations {
			loc := c.Servers[i].Locations[j]
			wcfg, ok := EffectiveWAF(c, loc)
			if !ok {
				wafReport.unprotected(c.Servers[i], loc)
				continue
			}
			fw := globalFW
			if loc.WAF != nil || fw == nil {
				var err error
				fw, err = newFirewall(ctx, wcfg, waf.Options{
					Logger: f.Log,
					Hooks: waf.Hooks{
						OnEvent:              f.Metrics.ObserveWAFEvent,
						OnTransaction:        f.Metrics.ObserveWAFTransaction,
						OnInvestigationEvent: f.Metrics.ObserveWAFInvestigationEvent,
					},
					Versions:      f.Versions,
					Investigation: invStore,
					Verification:  f.wafVerification,
					Governor:      f.Inspection,
				})
				if err != nil {
					return nil, fmt.Errorf("servers[%d].locations[%d]: %w", i, j, err)
				}
				gen.Stage(fw)
				if loc.WAF == nil {
					globalFW = fw
				}
			}
			wafReport.protected(c.Servers[i], loc, fw.Info())
			location := [2]int{i, j}
			wafByLocation[location] = fw
			scopeKind := "global"
			if loc.WAF != nil {
				scopeKind = "override"
				gen.wafDigestByLoc[[2]int{i, j}] = fw.SourceDigest()
				ovKey := wafRouteIdentityKey(c.Servers[i], loc, ordinals[i][j])
				gen.wafOverridePolicyRaw[ovKey] = fw.RawPolicyDigest()
				gen.wafOverrideExtRaw[ovKey] = fw.SourceDigest()
				gen.wafOverrideAssets[ovKey] = fw.ExternalAssets()
			}
			var routeID string
			if loc.RouteID != nil {
				routeID = *loc.RouteID
			}
			wafRouteAttrByLocation[location] = waf.RouteAttribution{
				RouteID:             routeID,
				Listen:              c.Servers[i].Listen,
				ServerNames:         append([]string(nil), c.Servers[i].ServerNames...),
				MatchType:           matchTypeOrDefault(loc.Match.Type),
				PathPattern:         loc.Match.Path,
				MatchOrdinal:        ordinals[i][j],
				Scope:               scopeKind,
				Methods:             append([]string(nil), loc.Match.Methods...),
				CanonicalPredicates: f.Versions.RoutePredicates(declaredWAFRouteMatch(rawWAFConfig, i, j, loc.Match)),
			}
		}
	}
	if globalFW != nil {
		gen.wafGlobalDigest = globalFW.SourceDigest()
		gen.wafGlobalPolicyRaw = globalFW.RawPolicyDigest()
		gen.wafGlobalAssets = globalFW.ExternalAssets()
	}
	gen.wafPolicy = wafReport.finish(time.Now())
	if waf.Compiled {
		gen.wafPolicy.IndexRouteIDs(c)
	}
	gen.wafActiveCounts = wafReport.activeCounts
	// Route-aware minimum budget (ADR 0032 §7): every inspected route's
	// single worst-case request must fit the aggregate budget. Checked here so
	// startup, reload and admin apply share one calculation; observe mode
	// only warns.
	inspectionRoutes := inspectionRouteFacts(c, pluginSet.InspectionFacts, func(i, j int, _ config.ServerConfig, _ config.LocationConfig) *inspection.WAFFacts {
		fw := wafByLocation[[2]int{i, j}]
		if fw == nil {
			return nil
		}
		facts := fw.InspectionFacts()
		return &facts
	})
	inspectionReq, inspectionWarning, err := inspectionRequirement(c, inspectionRoutes)
	if err != nil {
		return nil, err
	}
	if inspectionWarning != nil && f.Log != nil {
		f.Log.Warn("inspection configuration below a minimum", "error", inspectionWarning)
	}
	gen.inspectionReq = inspectionReq
	locWAF := func(i, j int) middleware.Middleware {
		location := [2]int{i, j}
		fw := wafByLocation[location]
		if fw == nil {
			return nil
		}
		route := wafRouteAttrByLocation[location]
		source := f.wafRouteAttributionSource(route, rawWAFConfig, c.Servers[i].Locations[j].Match, i, j, gen.PublishedGeneration)
		return fw.RouteMiddlewareSource(source, gen.PublishedGeneration)
	}
	locWAFSibling := func(srv config.ServerConfig, loc config.LocationConfig) middleware.Middleware {
		if len(wafByLocation) == 0 || f.wafVerification == nil || loc.RouteID == nil || *loc.RouteID == "" || loc.Withdrawn {
			return nil
		}
		scope := "global"
		if loc.WAF != nil {
			scope = "override"
		}
		return waf.UnprotectedVerificationMiddleware(f.wafVerification, f.Versions, waf.RouteAttribution{
			RouteID: *loc.RouteID, Listen: srv.Listen, Scope: scope,
		}, gen.PublishedGeneration)
	}

	// locPreflightRateLimit is the CORS preflight terminator's own rate guard
	// (ADR 0018 §10): the location's effective rate policy (own or global),
	// evaluated a second time in its own scope so it shares no bucket with the
	// identity-aware limiter that guards actual requests after authentication.
	// key is overridden to the canonical client address unconditionally —
	// jwt:<claim> and header:<name> cannot be evaluated before auth, and
	// falling back to an unkeyed global bucket would let one client limit
	// everyone. It reports through the existing counter with the existing "ip"
	// kind; no new metric, no new label. No effective rate policy means no
	// guard, consistent with an ordinary request to the same route.
	locPreflightRateLimit := func(srv config.ServerConfig, loc config.LocationConfig) middleware.Middleware {
		rl := c.RateLimit
		scope := "preflight:global"
		if loc.RateLimit != nil {
			rl = *loc.RateLimit
			scope = "preflight:" + LocationScope(srv, loc)
		}
		if !rl.Enabled {
			return nil
		}
		return f.RLStore.ObservedRateLimit(scope, rl.Rate, rl.Burst, middleware.RateOwnerPreflight, "", "ip", func() {
			f.Metrics.ObserveRateLimited("ip")
		})
	}

	fallbackVerifiers := make(map[string]middleware.ClientCertVerifier)
	for _, srv := range c.Servers {
		if !AddrServesTLS(c.Servers, srv.Listen) && (srv.TLS == nil || !srv.TLS.ClientAuth.Active()) {
			continue
		}
		if _, exists := fallbackVerifiers[srv.Listen]; exists {
			continue
		}
		verifier, err := server.BuildClientCertVerifier(c.Servers, srv.Listen)
		if err != nil {
			return nil, fmt.Errorf("listen %s client_auth verifier: %w", srv.Listen, err)
		}
		fallbackVerifiers[srv.Listen] = verifier
	}

	// Compose the per-location modifiers. WASM middleware plugins run
	// OUTERMOST (edge position) so they can inspect or block a request before
	// authentication; server-level plugins wrap location-level ones. Inside
	// the plugins, authentication wraps rate limiting, making validated JWT
	// claims available to a "jwt:<claim>" rate-limit key. All stay modifiers
	// that compose around the action; none is an action itself.
	locModifier := func(i, j int, srv config.ServerConfig, loc config.LocationConfig) middleware.Middleware {
		au := locAuth(i, j, loc)
		rl := locRateLimit(srv, loc)
		var qb *quotaBinding
		if quotaCandidate != nil {
			qb = quotaCandidate.BindingForServer(loc.QuotaPolicy, i)
		}
		var observeQuota func(string, string, string)
		if f.Metrics != nil {
			observeQuota = func(_ string, mode, reason string) {
				f.Metrics.ObserveQuotaDecision(mode, reason)
			}
		}
		qm := quotaMiddleware(qb, loc.QuotaOperation, f.Log, observeQuota)
		wf := locWAF(i, j)
		var sibling middleware.Middleware
		if wf == nil {
			sibling = locWAFSibling(srv, loc)
		}
		// The CORS preflight terminator (ADR 0018 §10) needs no config surface
		// of its own: an enabled cors policy is what turns it on, and it reuses
		// this same location's WAF (wf) and a rate limiter in its own scope.
		// nil when the location has no CORS policy, so it costs a location
		// without one nothing.
		cors := middleware.CompileCORS(loc.CORS)
		pf := middleware.Preflight(cors, locPreflightRateLimit(srv, loc), wf,
			quotaMiddleware(qb, "", f.Log, observeQuota))
		// Client-certificate handling applies when any server block on the
		// listener enables TLS or the location requires a client certificate.
		// It re-evaluates r.TLS against the listener's current client_auth
		// policy (mode, CA bundle, CRL, and SAN allow-list) on every request
		// (#642, #563), populates $ssl_client_* identity for proxied requests,
		// and rejects a request that lacks a required valid certificate with 403
		// without closing shared H2/H3 connections.
		var cc middleware.Middleware
		fallbackVerifier := fallbackVerifiers[srv.Listen]
		listenerTLS := AddrServesTLS(c.Servers, srv.Listen)
		if listenerTLS || (srv.TLS != nil && srv.TLS.ClientAuth.Active()) || loc.RequireClientCert {
			forward := listenerClientCertForward(c.Servers, srv.Listen, srv)
			locReqCert := loc.RequireClientCert || listenerClientAuthRequired(c.Servers, srv.Listen)
			cc = middleware.ClientCertWithVerifier(locReqCert, forward, fallbackVerifier)
		}
		var ab *admissionBinding
		if admissionCandidate != nil {
			ab = admissionCandidate.BindingForRoute(loc.AdmissionPolicy, i, j)
		}
		var pluginMW []middleware.Middleware
		for _, name := range srv.Plugins {
			if mw := pluginSet.Middleware(name); mw != nil {
				pluginMW = append(pluginMW, mw)
			}
		}
		for _, name := range loc.Plugins {
			if mw := pluginSet.Middleware(name); mw != nil {
				pluginMW = append(pluginMW, mw)
			}
		}
		// The jul-abi/v2 response point (ADR 0020 §6) is the innermost modifier:
		// inside the WAF, so WAF response inspection sees the plugin's output and
		// Jul's own policy denials never reach a response hook; outside BodyLimit
		// and the cache, so every served response (hit or miss) is presented and
		// the cache stores the origin representation.
		respPoint := pluginSet.ResponsePoint(append(append([]string(nil), srv.Plugins...), loc.Plugins...)...)
		var up middleware.Middleware
		if f.UploadBudget != nil || f.UploadSubpools != nil {
			up = uploadPacingMiddleware(c, srv, loc, f.UploadSubpools, f.Metrics, f.wrapPacingBudget)
		}
		var agent *agenttraffic.Dispatcher
		if policy := agentManager.Policy(loc.AgentTraffic); policy != nil {
			agent = policy.Dispatcher(loc.AgentTraffic, f.RLStore, f.Metrics.ObserveAgentTrafficDecision, loc.Expires == nil && !config.AgentTrafficManagedHeaders(loc.ResponseHeaders))
		}
		reserveAgentHeader := len(c.AgentTraffic) != 0
		namedPacing := namedPacingRoute(c, loc)
		if namedPacing != nil && f.Metrics != nil {
			namedPacing.onUploadRefusal = f.Metrics.ObserveUploadPacingRefusal
		}
		action, _ := router.ActionOf(loc)
		beginDownloadAtAction := f.DownloadSubpools != nil && (action != router.ActionProxy || loc.GRPC)
		if !reserveAgentHeader && au == nil && rl == nil && qm == nil && cc == nil && wf == nil && sibling == nil && pf == nil && len(pluginMW) == 0 && ab == nil && up == nil && namedPacing == nil && f.DownloadSubpools == nil {
			return nil
		}
		return func(next http.Handler) http.Handler {
			h := next
			if beginDownloadAtAction {
				action := h
				h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if middleware.BeginDownloadDeliveryGET(w, r) {
						action.ServeHTTP(w, r)
					}
				})
			}
			if agent != nil {
				h = agent.Handle(h)
			}
			if respPoint != nil {
				h = respPoint(h)
			}
			if namedPacing != nil {
				h = namedPacing.guard(h, f.Log)
			} else if f.DownloadSubpools != nil || up != nil {
				action := h
				h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if _, ok := middleware.PacingPreBodyAdmission(w, r); ok {
						action.ServeHTTP(w, r)
					}
				})
			}
			// The WAF runs just inside authentication and outside rate
			// limiting: an authenticated identity is available to rules,
			// while a request blocked by a rule is rejected before the
			// action runs. It sits before the global compression layer so
			// rules inspect the response body uncompressed.
			if wf != nil {
				h = wf(h)
			} else if sibling != nil {
				h = sibling(h)
			}
			// Upload pacing wraps the WAF so inspection reads the paced body
			// and each byte is charged once across inspection and forwarding,
			// and sits inside quota so a quota 429 never takes upload credit.
			paced := h
			if up != nil {
				paced = up(h)
			}
			if namedPacing != nil {
				h = namedPacing.beforeBody(h, paced, f.Log)
			} else if up != nil && f.DownloadSubpools != nil {
				inspection := h
				h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if middleware.HasPacingPreBodyRefusal(r.Context()) {
						inspection.ServeHTTP(w, r)
						return
					}
					paced.ServeHTTP(w, r)
				})
			} else {
				h = paced
			}
			if qm != nil {
				h = qm(h)
			}
			if rl != nil {
				h = rl(h)
			}
			if au != nil {
				h = au(h)
			}
			// The preflight terminator sits outside Auth (an approved
			// preflight always skips it — Fetch sends preflights without
			// credentials) and inside ClientCert, so a denied preflight that
			// falls through still gets the ordinary chain exactly as any other
			// request would (ADR 0018 §10).
			if pf != nil {
				if namedPacing == nil {
					h = pf(h)
				} else {
					next, preflight := h, pf(h)
					h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if !middleware.IsPreflight(r) || !bodylessNamedRequest(w, r) {
							next.ServeHTTP(w, r)
							return
						}
						empty := r.WithContext(r.Context())
						empty.Body, empty.ContentLength = http.NoBody, 0
						preflight.ServeHTTP(w, empty)
					})
				}
			}
			if cc != nil {
				h = cc(h)
			}
			// Apply plugin middleware in reverse so the first-listed wraps
			// outermost (server plugins before location plugins).
			for i := len(pluginMW) - 1; i >= 0; i-- {
				h = pluginMW[i](h)
			}
			if namedPacing != nil && len(pluginMW) != 0 {
				h = namedPacing.pluginGuard(h, f.Log)
			}
			if agent != nil {
				h = agent.Observe(h)
			} else if reserveAgentHeader {
				next := h
				h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					r.Header.Del(config.AgentClassHeader)
					next.ServeHTTP(w, r)
				})
			}
			if ab != nil {
				// Keep the low-cost guard outermost so saturated public
				// traffic is rejected before plugins, client auth or inspection.
				var observeAdmission func(string)
				if f.Metrics != nil {
					observeAdmission = f.Metrics.ObserveAdmissionDecision
				}
				h = admissionMiddleware(ab, fallbackVerifier, f.Log, observeAdmission)(h)
			}
			return h
		}
	}

	rtr, err := router.NewIndexed(c, builders, nil, locModifier, f.Log)
	if err != nil {
		return nil, err
	}

	// Compression is built once per reload and shared across listeners. It
	// is the innermost middleware so Metrics and the access log observe the
	// bytes actually sent on the wire. A configured encoder that is not
	// compiled into this build fails the reload with a clear error.
	var compress middleware.Middleware
	if c.Compression.IsEnabled() {
		cm, err := middleware.NewCompression(middleware.CompressionOptions{
			Encoders:   c.Compression.Encoders,
			Level:      c.Compression.Level,
			MinSize:    c.Compression.MinSize.Bytes(),
			Types:      c.Compression.Types,
			OnCompress: f.Metrics.ObserveCompression,
		})
		if err != nil {
			return nil, err
		}
		compress = cm
	}

	handlers := make(map[string]http.Handler)
	for _, addr := range UniqueListenAddrs(c.Servers) {
		// The trusted-proxy policy is compiled here, during Prepare, so a
		// malformed prefix aborts the reload before anything is published.
		policy, err := ClientAddressPolicy(c.Servers, addr)
		if err != nil {
			return nil, fmt.Errorf("listen %s: client_address: %w", addr, err)
		}
		base := rtr.For(addr)
		chainCompression := compress
		if f.DownloadBudget != nil || f.DownloadSubpools != nil {
			base, err = downloadPacingHandler(rtr, addr, c, f.DownloadSubpools, compress, f.Log, f.Metrics, f.wrapPacingBudget)
			if err != nil {
				return nil, err
			}
			chainCompression = nil
		}
		h := middleware.Chain(base, f.globalChain(policy, chainCompression, accessSet)...)
		// On plain HTTP listeners, answer ACME HTTP-01 challenges outermost so
		// certificate issuance/renewal works even when the listener otherwise
		// redirects to HTTPS. Non-challenge requests fall through to h.
		if f.RT.ACME != nil && !AddrServesTLS(c.Servers, addr) {
			h = f.RT.ACME.ChallengeHandler(h)
		}
		handlers[addr] = middleware.WithAccessSinks(h, accessSet)
	}

	pluginDigests := make(map[string]string, len(gen.pluginModules))
	for name, id := range gen.pluginModules {
		pluginDigests[name] = strings.TrimPrefix(id.Digest, "sha256:")
	}

	inputs := &server.LoadedServingInputs{
		StaticRoots: gen.staticRoots, HandlerInputs: gen.handlerInputs,
		AuthEvidence:           authEvidence,
		UpstreamPoolsUnchanged: f.PoolReg.StagedPoolsUnchanged(),
		EgressChanged:          gen.egressChanged,
	}
	return server.WrapHandlersWithLoadedAccess(handlers, gen.basicByLoc, gen.wafGlobalDigest, gen.wafDigestByLoc, pluginDigests, inputs), nil
}

// globalChain returns the per-listen-address middleware chain, outermost to
// innermost:
//
//	RequestID  — assigns/propagates the request id first so every inner layer
//	             (observers, Recover's panic log) sees it.
//	ClientAddr — derives the canonical client address from the trusted-proxy
//	             policy of THIS listen address. It sits at index 1: outside the
//	             router, so derivation precedes every read of the Host header
//	             and an attacker-chosen vhost cannot select its own trust
//	             policy; and outside the observers, so metrics, access logging,
//	             tracing and every per-location middleware read one identity.
//	FramingGuard — closes the connection after an HTTP/1.x request whose
//	             framing a front proxy could read differently (chunked, or
//	             HTTP/1.0 with a body and no Content-Length), RFC 9112 §6.3.
//	Tracing    — starts the server span and extracts W3C tracecontext just
//	             inside RequestID, so the trace id is in context before the
//	             observers record it. No-op unless built with the "otel" tag
//	             and enabled.
//	metrics    — observer: counts requests + latency by final status.
//	AccessLog  — observer: builds one record per request and fans it out to the
//	             configured sinks (stdout/file/syslog).
//	Recover    — converts a panic into a 500. It sits INSIDE the observers on
//	             purpose: it returns normally after recovering, so metrics and
//	             the access log still record the request as a 500 instead of it
//	             vanishing.
//	Compression— innermost wrapper so the observers' recorder counts the
//	             compressed (on-the-wire) byte count.
//
// Per-location concerns (rate limiting, body limit) are applied inside the
// router via LocationModifier, closer to the handler.
func (f *HandlerFactory) globalChain(policy *clientaddr.Policy, compress middleware.Middleware, accessSet *middleware.AccessSinkSet) []middleware.Middleware {
	mws := []middleware.Middleware{
		middleware.RequestID(),
		middleware.ClientAddress(policy, f.Log, f.Metrics.ObserveClientAddrDerivation),
		middleware.FramingGuard(),
		f.RT.Tracer.Middleware,
		f.Metrics.Middleware,
	}
	if accessSet != nil {
		mws = append(mws, middleware.AccessLogSet(accessSet))
	}
	if f.DownloadBudget != nil || f.DownloadSubpools != nil {
		// Observers must see transition refusals; response finalization stays inside the lease.
		mws = append(mws, downloadPacingFence(f.DownloadBudget, f.Metrics, f.Log))
	}
	mws = append(mws, middleware.Recover(f.Log))
	if compress != nil {
		mws = append(mws, compress)
	}
	return mws
}

// upstreamKeysUsed returns the distinct (name, scheme) pairs referenced by
// proxy, gRPC passthrough, and gRPC transcoding locations. Only configured
// upstreams (present in the upstreams index) are included; concrete host:port
// targets are ignored because they build ad-hoc pools outside the registry.
func upstreamKeysUsed(c *config.Config, upstreams map[string]config.UpstreamConfig) []upstream.PoolSnapshotKey {
	seen := make(map[string]struct{})
	var keys []upstream.PoolSnapshotKey
	add := func(name, scheme string) {
		if _, ok := upstreams[name]; !ok {
			return
		}
		if scheme == "" {
			scheme = "http"
		}
		key := name + "\x1f" + scheme
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		keys = append(keys, upstream.PoolSnapshotKey{Name: name, Scheme: scheme})
	}

	for i := range c.Servers {
		for j := range c.Servers[i].Locations {
			loc := &c.Servers[i].Locations[j]
			if loc.ProxyPass != "" {
				if u, err := url.Parse(loc.ProxyPass); err == nil && u.Host != "" {
					add(u.Host, u.Scheme)
					if fallback := upstreams[u.Host].FallbackUpstream; fallback != "" {
						add(fallback, u.Scheme)
					}
				}
			}
			if loc.GRPCTranscode != nil && loc.GRPCTranscode.Target != "" {
				add(loc.GRPCTranscode.Target, "http")
			}
			if loc.Auth != nil {
				if loc.Auth.ForwardAuth != nil && loc.Auth.ForwardAuth.URL != "" {
					if u, err := url.Parse(loc.Auth.ForwardAuth.URL); err == nil && u.Host != "" {
						add(u.Hostname(), u.Scheme)
					}
				}
				if loc.Auth.JWT != nil && loc.Auth.JWT.JWKSURL != "" {
					if u, err := url.Parse(loc.Auth.JWT.JWKSURL); err == nil && u.Host != "" {
						add(u.Hostname(), u.Scheme)
					}
				}
			}
		}
	}
	return keys
}

// authDependencyPool resolves a forward-auth or JWKS URL to the pool that
// bounds and balances calls to it.
//
// A host naming a configured upstream resolves to that pool, so an auth service
// can be replicated and load-balanced like any other backend; anything else
// becomes a pool of one, which changes no behaviour but does bring the
// dependency under the same admission, passive health and retry accounting.
//
// An empty URL yields a nil pool: the dependency is not configured.
func (f *HandlerFactory) authDependencyPool(ctx context.Context, rawURL string, upstreams map[string]config.UpstreamConfig) (*upstream.Pool, error) {
	if strings.TrimSpace(rawURL) == "" {
		return nil, nil
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if u.Host == "" {
		return nil, fmt.Errorf("%q has no host", rawURL)
	}
	if up, ok := upstreams[u.Hostname()]; ok {
		if f.PoolReg != nil {
			pool, err := f.PoolReg.For(ctx, up, u.Scheme)
			if err != nil {
				return nil, err
			}
			// Auth dependencies share admission but do not yet register
			// terminal HTTP retirement owners. Stage the exclusion with
			// the consumer; no live drain policy changes on aborted builds.
			f.PoolReg.MarkMemberDrainUnsupported(pool)
			return pool, nil
		}
		return upstream.NewPool(up, u.Scheme)
	}

	addr := u.Host
	if u.Port() == "" {
		// The pool addresses a backend, which always carries a port; the URL
		// need not, so the scheme supplies the default it implies.
		if u.Scheme == "https" {
			addr = net.JoinHostPort(u.Hostname(), "443")
		} else {
			addr = net.JoinHostPort(u.Hostname(), "80")
		}
	}
	return upstream.NewPool(config.UpstreamConfig{
		Name:     u.Hostname(),
		Strategy: "round_robin",
		Servers:  []config.UpstreamServer{{Address: addr, Weight: 1}},
		MaxFails: 3,
	}, u.Scheme)
}
