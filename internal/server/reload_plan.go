// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"jul/internal/cachemeta"
	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/inspection"
	"jul/internal/lifecycle"
	"jul/internal/observability"
	"jul/internal/respwriter"
	"jul/internal/upstream"
)

// ReloadPlan is the single transaction object for a configuration reload. It
// owns every piece of candidate state from the moment the source config is
// loaded until it is either applied or aborted, so no live serving state is
// mutated during validation, lifecycle checks, or preparation.
//
// The planned phases are:
//
//  1. Resolve   — expand secrets, compute effective config + redaction state + candidate fingerprint.
//  2. Validate  — run structural/runtime validation on the raw source config.
//  3. Lifecycle — compare the candidate fingerprint against the startup fingerprint.
//  4. ChangeAssessment — prove whether serving inputs are unchanged.
//  5. Prepare   — build handlers, stage upstream/generation resources, and
//     prepare any PreparedRuntime components (e.g. #100's
//     candidate certificate providers for retained TLS addresses).
//  6. StageListeners — bind new TCP listeners (and HTTP/3 resources) without serving.
//  7. Publish   — commit the PreparedRuntime, handler generation, redaction,
//     configs and handler pointer.
//  8. Activate  — start serving on staged listeners.
//  9. Retire    — remove listeners no longer in the config and retire old handler generation.
//
// 10. PostCommit — apply dynamic side effects (log level, GOMAXPROCS, stream reload).
//
// On any failure before Publish, Abort must be called to release all candidate
// resources without touching live state.
type ReloadPlan struct {
	EffectiveVersion string
	s                *Server
	start            time.Time
	// ctx bounds the pre-publish phases. Post-publish work uses the process
	// context because Publish is the point of no return.
	ctx context.Context

	// rawConfig is the unexpanded configuration loaded from the source. It is
	// preserved inside Candidate on Resolve.
	rawConfig *config.Config

	// Candidate is the single immutable configuration object for this reload
	// transaction. It carries the raw (unexpanded) config, the resolved
	// effective config, the redaction state, and secret digests. Secrets are
	// resolved exactly once per reload (R7-05).
	Candidate *config.Candidate
	// PreparedAdmin is built before persistence for managed applies or during
	// Prepare for source-driven reloads, then installed exactly once at Publish.
	PreparedAdmin *PreparedCommit

	// Runtime is the closed, explicitly ordered prepared-resource aggregate for
	// typed runtime components that need candidate construction ahead of
	// Publish and bounded retirement of whatever they replace (D08, #90). It
	// commits nothing on its own; consumers such as #100/#98 add their
	// components during Prepare.
	Runtime *PreparedRuntime

	// StartupFP is the effective startup fingerprint the candidate is compared
	// against. It is captured from the server at plan creation.
	StartupFP lifecycle.Fingerprint

	// CandidateFP is the effective fingerprint of Candidate.Effective.
	CandidateFP lifecycle.Fingerprint

	// ServingChange is the result of the proof performed before Prepare.
	ServingChange ServingChangeAssessment
	// inspectionLimitsOnly is true when the candidate changes only a reviewed
	// set of process-wide inspection limits and can publish without rebuilding
	// generation-owned resources.
	inspectionLimitsOnly      bool
	inspectionLimitsVersion   uint64
	inspectionGeneration      uint64
	inspectionLimits          *inspectionLimitsComponent
	pacingPublications        []*downloadbudget.Publication
	pacingSubpoolPublications []*downloadbudget.SubpoolConfiguration
	pacingPrepared            bool
	pacingTuningOnly          bool
	pacingBorrowed            bool

	// Handlers is the per-listen-address handler tree built by the factory.
	Handlers map[string]http.Handler

	// GenID is the unique generation identifier for redaction registry
	// retirement.
	GenID uint64

	handlerCommit func() (snapshots upstream.SnapshotMap, retirePrev func())
	handlerAbort  func()

	oldAddrs        map[string]struct{}
	newAddrs        map[string]struct{}
	stagedListeners map[string]*listenerEntry
	bindErrs        []string

	keepOpenEntries       []string
	tlsNameReviewRoute    string
	grpcMappingReview     bool
	pluginRevisionReview  *PluginModuleChange
	nextAccessFiles       *LoadedAccessFiles
	pluginChanges         []PluginModuleChange
	cacheCutover          *cachemeta.CutoverResult
	waitEntryRetirements  func() []respwriter.EntryRetirementResult
	hasDeferredUnaryDrain bool

	// published is true once Publish has succeeded; it gates Abort safety.
	published          bool
	newActivation      bool
	listenersFinalized bool
	activation         uint64
	// phaseDurations records wall-clock time spent in each named phase.
	phaseDurations map[string]time.Duration
	publishGuard   *PublishGuard
}

// AdoptMetadata advances the accepted raw/effective configuration snapshot for
// a proven serving no-op while preserving the handler pointer, listeners,
// generation ID, and generation-owned resources. Candidate redaction metadata
// is merged into the current generation's entry in place: accepted secret
// metadata becomes active, while the immutable handler-generation base keeps a
// reference-to-literal rewrite from unmasking a value still held by live
// resources. No redaction generation is allocated or retired, and successive
// no-ops do not accumulate historical metadata secrets.
func (p *ReloadPlan) AdoptMetadata() {
	defer p.s.beginServingPublication()()
	p.adoptMetadata()
}

func (p *ReloadPlan) adoptMetadata() {
	previous := p.s.LiveSnapshot().ActivationID
	p.s.cfg = p.Candidate.Effective
	p.s.rawCfg = p.Candidate.Raw
	if current := p.s.handlers.Load(); current != nil {
		p.s.mergeRedactionGen(current.genID, p.Candidate.Redaction, p.Candidate.Effective)
	}
	p.publishRuntimeState()
	current := p.s.LiveSnapshot().ActivationID
	if previous != current && p.s.OnStreamUnchanged != nil {
		p.s.OnStreamUnchanged(previous, current)
	}
}

// PublishInspectionLimitsOnly atomically publishes a reviewed limits-only
// candidate without rebuilding handlers or guest instances. The expected
// governor version and serving generation prevent stale candidates from
// overwriting newer live policy.
func (p *ReloadPlan) PublishInspectionLimitsOnly() error {
	if !p.inspectionLimitsOnly || p.s.Inspection == nil {
		return fmt.Errorf("publish inspection limits: plan is not a limits-only publication")
	}
	if err := p.ctx.Err(); err != nil {
		return fmt.Errorf("publish inspection limits: %w", err)
	}
	start := time.Now()
	defer func() { p.phaseDurations["publish"] = time.Since(start) }()
	live := p.s.LiveSnapshot()
	if live.Generation != p.inspectionGeneration {
		return fmt.Errorf("publish inspection limits: serving generation changed from %d to %d", p.inspectionGeneration, live.Generation)
	}
	limits, err := inspection.LimitsFromConfig(p.Candidate.Effective, lifecycle.InitialGOMAXPROCS())
	if err != nil {
		return fmt.Errorf("prepare inspection limits: %w", err)
	}
	if limits, err = p.s.withRouteMinimum(limits, live.Generation); err != nil {
		return fmt.Errorf("prepare inspection limits: %w", err)
	}
	guestWarning, err := inspection.CheckGuestCapacityMinimum(limits, p.Candidate.Effective.Plugins)
	if err != nil {
		return fmt.Errorf("prepare inspection limits: %w", err)
	}
	defer p.s.beginServingPublication()()
	if err := p.ctx.Err(); err != nil {
		return fmt.Errorf("publish inspection limits: %w", err)
	}
	if err := p.s.Inspection.PublishLimitsIfVersion(p.inspectionLimitsVersion, limits); err != nil {
		return fmt.Errorf("publish inspection limits: %w", err)
	}
	if guestWarning != nil && p.s.log != nil {
		p.s.log.Warn("inspection configuration below a minimum", "error", guestWarning)
	}
	p.newActivation = true
	p.adoptMetadata()
	p.PreparedAdmin.Abort()
	p.published = true
	return nil
}

// newReloadPlan creates a plan for reloading raw (unexpanded) config into s.
// When candidate is non-nil it is used directly and secrets are not resolved
// again; this is the admin apply path that hands off the preflight candidate.
func (s *Server) newReloadPlan(ctx context.Context, raw *config.Config, candidate *config.Candidate, preparedAdmin *PreparedCommit) *ReloadPlan {
	return &ReloadPlan{
		s:               s,
		ctx:             ctx,
		start:           time.Now(),
		rawConfig:       raw,
		Candidate:       candidate,
		PreparedAdmin:   preparedAdmin,
		Runtime:         &PreparedRuntime{},
		publishGuard:    NewPublishGuard(),
		StartupFP:       s.startupFP,
		oldAddrs:        setOf(uniqueListenAddrs(s.cfg.Servers)),
		stagedListeners: make(map[string]*listenerEntry),
		phaseDurations:  make(map[string]time.Duration),
	}
}

// runPhase executes fn and records its duration under name. It returns early
// with ctx.Err() when the plan context is cancelled before fn runs.
func (p *ReloadPlan) runPhase(name string, fn func() error) error {
	if err := p.ctx.Err(); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	start := time.Now()
	err := fn()
	p.phaseDurations[name] = time.Since(start)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return p.ctx.Err()
}

// phaseDurationMS returns the duration of a named phase in milliseconds.
func (p *ReloadPlan) phaseDurationMS(name string) int64 {
	if d, ok := p.phaseDurations[name]; ok {
		return d.Milliseconds()
	}
	return 0
}

// Resolve builds the immutable Candidate for this reload and computes the
// candidate fingerprint. Secrets are resolved exactly once here, unless a
// candidate was already supplied by the admin preflight handoff.
func (p *ReloadPlan) Resolve() error {
	return p.runPhase("resolve", func() error {
		if p.Candidate == nil {
			candidate, err := config.NewCandidate(p.rawConfig)
			if err != nil {
				return fmt.Errorf("candidate: %w", err)
			}
			p.Candidate = candidate
		}
		p.EffectiveVersion = p.s.versions.Config(p.Candidate.Effective)
		p.CandidateFP = lifecycle.ComputeFingerprint(p.Candidate.Effective)
		p.newAddrs = setOf(uniqueListenAddrs(p.Candidate.Effective.Servers))
		return nil
	})
}

// Validate runs the configured runtime validator against the already-resolved
// effective candidate. Validating the same Candidate.Effective that will be
// published guarantees that a secret rotation between resolve and validate
// cannot make validation inspect different bytes from those that are published
// (R6-07, R7-05).
func (p *ReloadPlan) Validate() error {
	return p.runPhase("validate", func() error {
		if p.s.validate == nil {
			return nil
		}
		if err := p.s.validate(p.ctx, p.Candidate.Effective); err != nil {
			return fmt.Errorf("validate: %w", err)
		}
		return nil
	})
}

// Lifecycle checks restart-required classification using the effective startup
// and candidate fingerprints, then checks for bind-time listener property
// changes that require a rebind.
func (p *ReloadPlan) Lifecycle() error {
	return p.runPhase("lifecycle", func() error {
		if reason, need := lifecycle.RestartRequired(p.StartupFP, p.CandidateFP); need {
			return fmt.Errorf("restart_required: %s", reason)
		}
		if reason, need := p.s.listenerBoundRebindRequired(p.Candidate.Effective); need {
			return fmt.Errorf("restart_required: %s", reason)
		}
		if reason, need := ACMERestartRequired(p.s.cfg.Servers, p.Candidate.Effective.Servers); need {
			return fmt.Errorf("restart_required: %s", reason)
		}
		return nil
	})
}

// Prepare builds the handler tree and stages the upstream/generation resources.
// It does not commit anything; Publish/Abort must follow.
func (p *ReloadPlan) Prepare() error {
	return p.runPhase("prepare", func() error {
		var inspectionLimitsVersion uint64
		var candidateLimits inspection.Limits
		if p.s.Inspection != nil {
			inspectionLimitsVersion = p.s.Inspection.Snapshot().LimitsVersion
			var err error
			candidateLimits, err = inspection.LimitsFromConfig(p.Candidate.Effective, lifecycle.InitialGOMAXPROCS())
			if err != nil {
				return fmt.Errorf("prepare inspection limits: %w", err)
			}
			if _, err := inspection.CheckGuestCapacityMinimum(candidateLimits, p.Candidate.Effective.Plugins); err != nil {
				return fmt.Errorf("prepare inspection limits: %w", err)
			}
		}
		if p.PreparedAdmin == nil && p.s.PrepareAdmin != nil {
			prepared, err := p.s.PrepareAdmin(p.Candidate.Effective.Admin)
			if err != nil {
				return fmt.Errorf("prepare admin auth: %w", err)
			}
			p.PreparedAdmin = prepared
		}
		ctx := WithPublishGuard(p.ctx, p.publishGuard)
		if p.pacingTuningOnly {
			ctx = WithPacingTuningProof(ctx)
		}
		handlers, genID, commit, abort, err := p.s.factory(config.WithRawConfig(ctx, p.Candidate.Raw), p.Candidate.Effective)
		if err != nil {
			return fmt.Errorf("build: %w", err)
		}
		p.pacingBorrowed = pacingTuningBorrowed(ctx)
		p.Handlers = handlers
		p.GenID = genID
		p.handlerCommit = commit
		p.handlerAbort = abort

		if p.s.Inspection != nil {
			limits, err := p.s.withRouteMinimum(candidateLimits, p.GenID)
			if err != nil {
				return fmt.Errorf("prepare inspection limits: %w", err)
			}
			p.inspectionLimits = &inspectionLimitsComponent{
				governor: p.s.Inspection,
				limits:   limits,
				version:  inspectionLimitsVersion,
			}
		}

		certRotation, err := p.s.prepareCertRotation(p.Candidate.Effective)
		if err != nil {
			return fmt.Errorf("prepare certificates: %w", err)
		}
		if certRotation != nil {
			p.Runtime.add(certRotation)
		}
		clientAuth, err := p.s.prepareClientAuthRotation(p.Candidate.Effective)
		if err != nil {
			return fmt.Errorf("prepare client auth: %w", err)
		}
		if clientAuth != nil {
			p.Runtime.add(clientAuth)
			for _, swap := range clientAuth.swaps {
				if swap.newFP != swap.entry.clientAuthFP {
					p.publishGuard.markClientAuthChanged(swap.entry.addr)
				}
			}
		}
		p.nextAccessFiles = captureLoadedAccessFilesFromHandlers(p.Candidate.Effective, p.Handlers)
		if p.tlsNameReviewRoute != "" && !sameTLSNameReviewInputs(p.s.loadedAccessFiles, p.nextAccessFiles, p.tlsNameReviewRoute) {
			return fmt.Errorf("prepared backend TLS inputs differ from the serving generation outside the reviewed server name")
		}
		p.s.mu.Lock()
		p.nextAccessFiles.applyLiveMTLSListeners(p.s.listeners, nil)
		p.s.mu.Unlock()
		if clientAuth != nil {
			p.nextAccessFiles.applyMTLSRotation(clientAuth)
		}
		return nil
	})
}

// StageListeners binds every newly added listen address without starting the
// accept loop. On any bind failure it records the error and returns a non-nil
// error; successfully staged entries are retained so Abort can close them.
func (p *ReloadPlan) StageListeners() error {
	return p.runPhase("stage_listeners", func() error {
		for addr := range p.newAddrs {
			if _, existed := p.oldAddrs[addr]; existed {
				continue
			}
			entry, err := p.s.buildListenerEntry(addr, p.Candidate.Effective)
			if err != nil {
				p.bindErrs = append(p.bindErrs, addr+": "+err.Error())
				p.s.log.Error("reload: failed to stage new listener", "addr", addr, "error", err)
				continue
			}
			p.stagedListeners[addr] = entry
			p.s.log.Debug("reload: staged new listener (not yet serving)", "addr", addr)
		}
		if len(p.bindErrs) > 0 {
			return fmt.Errorf("bind: %s", strings.Join(p.bindErrs, "; "))
		}
		return nil
	})
}

// PreparePacingPublication reserves each direction's policy until publication
// or abort. Scope-changing publications also hold that direction's fence.
func (p *ReloadPlan) PreparePacingPublication() error {
	if p.pacingPrepared || p.s == nil || p.Candidate == nil {
		return nil
	}
	type change struct {
		dir         pacingDirection
		before      *downloadbudget.Policy
		after       *downloadbudget.Policy
		samePolicy  bool
		poolChange  bool
		scopeChange bool
	}
	var changes []change
	// Leaving a direction unfenced needs the config proof and proven-unchanged
	// loaded inputs: a changed WAF ruleset, certificate or module changes
	// handlers under an otherwise identical configuration.
	uploadOnly := UploadOnlyChange(p.s.cfg, p.Candidate.Effective)
	downloadPoolOnly := DownloadPoolOnlyChange(p.s.cfg, p.Candidate.Effective)
	overridesOnly := uploadOnly && UploadOverrideOnlyChange(p.s.cfg, p.Candidate.Effective)
	if (uploadOnly || downloadPoolOnly) && !p.pacingInputsUnchanged() {
		uploadOnly, overridesOnly, downloadPoolOnly = false, false, false
	}
	for _, dir := range p.s.pacingDirections() {
		before, after := dir.policy(p.s.cfg), dir.policy(p.Candidate.Effective)
		policyChange, routeChange := dir.selectionInputsChanged(p.s.cfg, p.Candidate.Effective)
		same := !policyChange
		poolChange := dir.pools != nil && (!poolConfigsEqual(dir, p.s.cfg, p.Candidate.Effective) ||
			((before == nil) != (after == nil)))
		scopeChange := dir.pools != nil && routeChange
		if dir.pools == nil && before == nil && after == nil {
			continue
		}
		if before == nil && after == nil && !poolChange {
			continue
		}
		// An upload-only edit leaves download admission open: its budget,
		// policy and eligibility are unchanged across the generation swap.
		// Route timer overrides apply to new uploads and fence neither direction.
		if same && !poolChange && !scopeChange &&
			(p.ServingChange.NoChange || (uploadOnly && !dir.scoped) || (downloadPoolOnly && dir.scoped) || overridesOnly) {
			continue
		}
		if dir.manager == nil && !poolChange {
			return fmt.Errorf("%s pacing: manager unavailable", dir.name)
		}
		changes = append(changes, change{
			dir: dir, before: before, after: after, samePolicy: same,
			poolChange: poolChange, scopeChange: scopeChange,
		})
	}
	if len(changes) == 0 {
		p.pacingPrepared = true
		return nil
	}
	if p.pacingTuningOnly && !p.pacingInputsUnchanged() {
		p.pacingTuningOnly = false
		if p.pacingBorrowed {
			if p.handlerAbort != nil {
				p.handlerAbort()
				p.handlerAbort = nil
				p.handlerCommit = nil
			}
			p.Runtime.Abort()
			p.Runtime = &PreparedRuntime{}
			p.publishGuard = NewPublishGuard()
			p.nextAccessFiles = nil
			if err := p.Prepare(); err != nil {
				return fmt.Errorf("prepare full reload after pacing input change: %w", err)
			}
		}
	}
	if p.pacingTuningOnly {
		release, checkErr := p.publishGuard.PauseAndCheck()
		if checkErr != nil {
			return fmt.Errorf("publish preflight: %w", checkErr)
		}
		release()
		// Keep the live handlers and their caches; the prepared tree was needed
		// only to prove that no external serving inputs changed.
		if p.handlerAbort != nil {
			p.handlerAbort()
			p.handlerAbort = nil
			p.handlerCommit = nil
		}
		p.PreparedAdmin.Abort()
		p.Runtime.Abort()
		if p.inspectionLimits != nil {
			// Validate against the retained generation without republishing its limits.
			limits, limitsErr := inspection.LimitsFromConfig(p.Candidate.Effective, lifecycle.InitialGOMAXPROCS())
			if limitsErr != nil {
				return fmt.Errorf("prepare inspection limits: %w", limitsErr)
			}
			if _, limitsErr = p.s.withRouteMinimum(limits, p.s.handlers.Load().genID); limitsErr != nil {
				return fmt.Errorf("prepare inspection limits: %w", limitsErr)
			}
		}
	}
	ctx := p.ctx
	cancel := func() {}
	if _, bounded := ctx.Deadline(); !bounded && !p.pacingTuningOnly {
		timeout := p.s.cfg.Global.ReloadTimeout.Std()
		if timeout <= 0 {
			timeout = 10 * time.Second
		}
		ctx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()
	publications := make([]*downloadbudget.Publication, 0, len(changes))
	subpoolPublications := make([]*downloadbudget.SubpoolConfiguration, 0, len(changes))
	for _, c := range changes {
		if c.dir.pools != nil {
			if c.dir.manager != nil && !p.pacingTuningOnly && (c.before != nil || c.after != nil) {
				var publication *downloadbudget.Publication
				var err error
				_, beforePools, _ := c.dir.poolConfig(p.s.cfg)
				_, afterPools, _ := c.dir.poolConfig(p.Candidate.Effective)
				flat := len(beforePools) == 0 && len(afterPools) == 0
				if flat && !c.dir.scoped && !uploadOnly {
					publication, err = p.prepareFlatDownloadPacing(ctx, c.dir)
				} else if !c.samePolicy || c.scopeChange || (c.dir.scoped && uploadGlobalTimersChanged(p.s.cfg, p.Candidate.Effective)) {
					publication, err = p.prepareScopedSubpoolPacing(ctx, c.dir)
				} else if flat && c.after != nil {
					publication, err = p.prepareScopedPacing(ctx, c.dir, nil, false)
				}
				if err != nil {
					releasePacingPublications(publications)
					releaseSubpoolConfigurations(subpoolPublications)
					return fmt.Errorf("prepare %s pacing publication: %w", c.dir.name, err)
				}
				if publication != nil {
					publications = append(publications, publication)
				}
			}
			if c.poolChange {
				parent, children, lending := c.dir.resolvedPoolConfig(p.Candidate.Effective)
				configuration, err := c.dir.pools.PrepareConfigurationWithLending(parent, children, lending)
				if err != nil {
					releasePacingPublications(publications)
					releaseSubpoolConfigurations(subpoolPublications)
					return fmt.Errorf("prepare %s subpool publication: %w", c.dir.name, err)
				}
				configuration.SetEnabled(c.after != nil)
				if p.pacingTuningOnly && !c.samePolicy {
					configuration.KeepAdmissionOpen()
				}
				subpoolPublications = append(subpoolPublications, configuration)
			}
			continue
		}
		var publication *downloadbudget.Publication
		var err error
		switch {
		case p.pacingTuningOnly && c.samePolicy:
			continue
		case p.pacingTuningOnly:
			publication, err = c.dir.manager.PrepareTuning(ctx, *c.after)
		case c.dir.scoped:
			publication, err = p.prepareScopedPacing(ctx, c.dir, c.after, true)
		case c.samePolicy && c.after != nil && compareDownloadPacingScope(p.s.cfg, p.Candidate.Effective, true):
			publication, err = c.dir.manager.PrepareUnchangedScopePublication(ctx, *c.after)
		default:
			publication, err = c.dir.manager.PreparePublication(ctx, c.after)
		}
		if err != nil {
			releasePacingPublications(publications)
			releaseSubpoolConfigurations(subpoolPublications)
			return fmt.Errorf("prepare %s pacing publication: %w", c.dir.name, err)
		}
		publications = append(publications, publication)
	}
	p.pacingPublications = publications
	p.pacingSubpoolPublications = subpoolPublications
	p.pacingPrepared = true
	return nil
}

func (p *ReloadPlan) prepareFlatDownloadPacing(ctx context.Context, dir pacingDirection) (*downloadbudget.Publication, error) {
	if !FlatDownloadPacingDrains(p.s.cfg, p.Candidate.Effective) {
		return dir.manager.PrepareFlatFence(ctx, false)
	}
	if dir.policy(p.s.cfg) == nil {
		return dir.manager.PrepareFlatFence(ctx, true)
	}
	predicates, err := dir.scopePredicates(p.s.cfg, p.Candidate.Effective)
	if err != nil {
		return nil, err
	}
	return dir.manager.PrepareFlatScopedFence(ctx, func(scope any) bool {
		_, drain := predicates(scope)
		return drain
	})
}

// prepareScopedPacing fences new uploads whose eligibility could change and
// drains in-flight unpaced uploads the candidate's route selection makes
// eligible. Uploads not yet reading their body are refused instead.
func (p *ReloadPlan) prepareScopedPacing(ctx context.Context, dir pacingDirection, after *downloadbudget.Policy, drain bool) (*downloadbudget.Publication, error) {
	current, err := uploadEligibility(p.s.cfg)
	if err != nil {
		return nil, err
	}
	candidate, err := uploadEligibility(p.Candidate.Effective)
	if err != nil {
		return nil, err
	}
	fence := func(scope any) bool { return current(scope) || candidate(scope) }
	return dir.manager.PrepareScopedPublication(ctx, after, fence, func(scope any) bool { return drain && candidate(scope) })
}

func (p *ReloadPlan) prepareScopedSubpoolPacing(ctx context.Context, dir pacingDirection) (*downloadbudget.Publication, error) {
	predicates, err := dir.scopePredicates(p.s.cfg, p.Candidate.Effective)
	if err != nil {
		return nil, err
	}
	fence := func(scope any) bool {
		affected, _ := predicates(scope)
		return affected
	}
	if dir.scoped && dir.policy(p.Candidate.Effective) == nil {
		return dir.manager.PrepareUploadDisable(ctx, fence)
	}
	drain := func(scope any) bool {
		_, candidateEligible := predicates(scope)
		return candidateEligible
	}
	_, afterPools, _ := dir.poolConfig(p.Candidate.Effective)
	if dir.scoped && len(afterPools) == 0 {
		return dir.manager.PrepareFlatUploadPublication(ctx, fence, drain)
	}
	return dir.manager.PrepareScopedPublication(ctx, nil, fence, drain)
}

func (p *ReloadPlan) pacingInputsUnchanged() bool {
	if !p.preparedExternalInputsUnchanged() {
		return false
	}
	cfg := p.Candidate.Effective
	if !servingServersEqual(p.s.rawCfg, p.Candidate.Raw) {
		for _, tr := range ComputePublishEntryTransitions(
			p.s.rawCfg, p.s.cfg, p.s.loadedAccessFiles,
			p.Candidate.Raw, cfg, p.nextAccessFiles, nil, p.keepOpenEntries,
		) {
			if tr.Retire || tr.Removed || tr.KeepOpen ||
				tr.FromServerIndex != tr.ToServerIndex || tr.FromLocationIndex != tr.ToLocationIndex ||
				tr.FromRouteID != tr.ToRouteID {
				return false
			}
		}
	}
	return true
}

func (p *ReloadPlan) preparedExternalInputsUnchanged() bool {
	if p.s.handlers.Load() == nil || p.nextAccessFiles == nil {
		return false
	}
	cfg := p.Candidate.Effective
	before, after := p.s.loadedAccessFiles, p.nextAccessFiles
	if rev := p.pluginRevisionReview; rev != nil {
		if !samePluginRevisionInputs(before, after, cfg, *rev) {
			return false
		}
	} else if !before.samePacingInputs(after, cfg) {
		return false
	}
	if (p.Runtime != nil && len(p.Runtime.components) != 0) ||
		(p.PreparedAdmin != nil && p.PreparedAdmin.ExternalInputsChanged) {
		return false
	}
	if !p.s.staticCertificatesUnchanged(cfg) || !p.s.clientAuthUnchanged(cfg) ||
		!p.s.adminTLSInputsUnchanged(cfg.Admin) || !p.s.adminRuntimeHealthy(cfg.Admin) {
		return false
	}
	if p.pluginRevisionReview != nil {
		return true
	}
	_, unchanged := p.s.pluginModulesUnchanged(cfg.Plugins)
	return unchanged
}

// Publish promotes the prepared generation to live, installs the new redaction
// state, and atomically publishes the new handler generation and configs. It
// must be called only after Prepare and StageListeners have succeeded. The
// returned retire callback closes the previous generation's resources and must
// be invoked only after that generation has drained.
func (p *ReloadPlan) Publish() (retirePrev func(), err error) {
	if err := p.ctx.Err(); err != nil {
		return nil, fmt.Errorf("publish: %w", err)
	}
	if p.grpcMappingReview && !p.preparedExternalInputsUnchanged() {
		return nil, fmt.Errorf("prepared external inputs differ from the serving generation during the reviewed unary mapping change")
	}
	if p.pluginRevisionReview != nil && !p.preparedExternalInputsUnchanged() {
		return nil, fmt.Errorf("prepared external inputs differ beyond the reviewed WASM module revision")
	}
	if err := p.PreparePacingPublication(); err != nil {
		return nil, err
	}
	pacingPublications := p.pacingPublications
	subpoolPublications := p.pacingSubpoolPublications
	defer releasePacingPublications(pacingPublications)
	defer releaseSubpoolConfigurations(subpoolPublications)
	pacingPublished := len(pacingPublications) > 0 || len(subpoolPublications) > 0
	start := time.Now()
	defer func() {
		p.phaseDurations["publish"] = time.Since(start)
		if err == nil {
			p.published = true
		}
	}()
	defer p.s.beginServingPublication()()
	p.newActivation = true
	defer func() {
		if err == nil {
			p.activation = p.s.runtimeState.Load().ActivationID
		}
	}()
	if p.pacingTuningOnly && pacingPublished {
		if err := p.ctx.Err(); err != nil {
			return nil, fmt.Errorf("publish: %w", err)
		}
		current := p.s.handlers.Load()
		p.s.mergeRedactionGen(current.genID, p.Candidate.Redaction, p.Candidate.Effective)
		p.s.cfg = p.Candidate.Effective
		p.s.rawCfg = p.Candidate.Raw
		state := p.runtimeState(current.genID)
		commitPacingPublications(pacingPublications, func() {
			commitSubpoolConfigurations(subpoolPublications, func() {
				p.s.storeRuntimeState(state)
			})
		})
		return nil, nil
	}
	releaseGuard, err := p.publishGuard.PauseAndCheck()
	if err != nil {
		return nil, fmt.Errorf("publish preflight: %w", err)
	}
	guardReleased := false
	defer func() {
		if !guardReleased {
			releaseGuard()
		}
	}()
	if err := p.ctx.Err(); err != nil {
		return nil, fmt.Errorf("publish: %w", err)
	}
	// Commit the staged upstream pools first, then capture the generation-scoped
	// snapshots from the now-live registry. This guarantees that the published
	// handler generation carries the backend view of the configuration it
	// represents, not the previous generation's live state.
	if p.inspectionLimits != nil {
		if err := p.inspectionLimits.publish(); err != nil {
			return nil, fmt.Errorf("publish inspection limits: %w", err)
		}
	}
	// Reused pools can change at Commit while old native handlers still serve.
	p.s.grpcPoolGeneration.Store(0)
	snapshots, retirePrev := p.handlerCommit()
	if p.s.CacheCutoverResult != nil {
		p.cacheCutover = p.s.CacheCutoverResult(p.GenID)
	}
	if p.s.WAFSourceDigests != nil && p.nextAccessFiles != nil {
		gDig, byLoc := p.s.WAFSourceDigests(p.GenID)
		p.nextAccessFiles.applyWAFDigests(gDig, byLoc)
	}
	// Register the new generation's redaction state and install the union of
	// all active generations so in-flight requests on the previous generation
	// continue to have their secrets masked. The previous generation's retire
	// callback will remove its entry from the active set once it drains
	// (R6-06, R7-02).
	p.s.registerRedactionGen(p.GenID, p.Candidate.Redaction)

	// PreparedRuntime components (e.g. a future certificate provider swap)
	// commit before the new handler generation becomes reachable, so a new
	// vhost route can never be selected against a stale candidate mapping.
	p.s.mu.Lock()
	if p.s.loadedAccessFiles != nil && len(p.s.listeners) > 0 {
		p.s.loadedAccessFiles.applyLiveMTLSListeners(p.s.listeners, nil)
	}
	p.s.mu.Unlock()
	p.Runtime.Commit()
	p.s.mu.Lock()
	if p.nextAccessFiles != nil && (len(p.s.listeners) > 0 || len(p.stagedListeners) > 0) {
		p.nextAccessFiles.applyLiveMTLSListeners(p.s.listeners, p.stagedListeners)
	}
	p.s.mu.Unlock()

	// #99: publish the candidate root sampling ratio inside the same no-fail
	// Publish transaction, before candidate handlers/config become reachable.
	// Canonical config validation has already accepted the ratio, and the
	// observability seam performs one atomic immutable-state swap only: no OTel
	// provider/exporter/global-state rebuild, network I/O, teardown or failure.
	observability.UpdateTracingSampleRatio(p.Candidate.Effective.Observability.Tracing.SampleRatio)

	// #106: publish the effective concurrent-connection admission cap in
	// place on every retained listener. This is no-fail and happens before the
	// candidate config/runtime snapshot becomes visible; staged listeners were
	// already built with the candidate cap.
	p.s.updateConnectionLimits(p.Candidate.Effective)

	// Optional final-tranche ACME policy: the process-lifetime ACME manager owns
	// a stable OCSP wrapper whose atomic policy is safe to switch at Publish.
	p.s.updateACMEOCSPPolicy(p.Candidate.Effective.Servers)
	p.s.stopUnusedACMEManager(p.Candidate.Effective.Servers)

	// Alt-Svc max-age hot reload (#161): unlike certificate rotation, building
	// a header value cannot fail, so this has no Prepare/Abort phase and runs
	// directly here, updating every retained HTTP/3 listener's advertised
	// state in place without touching the TCP or UDP listener.
	p.s.updateAltSvcState(p.Candidate.Effective)

	prevGen := p.s.handlers.Load()
	var prevGenID uint64
	if prevGen != nil {
		prevGenID = prevGen.genID
	}
	if p.s.PluginModuleChanges != nil {
		p.pluginChanges = p.s.PluginModuleChanges(p.GenID)
	}
	transitions := ComputePublishEntryTransitions(
		p.s.rawCfg, p.s.cfg, p.s.loadedAccessFiles,
		p.Candidate.Raw, p.Candidate.Effective, p.nextAccessFiles,
		p.pluginChanges, p.keepOpenEntries,
	)
	if p.s.exchanges.ActiveCount() > 0 {
		for _, tr := range transitions {
			if tr.Retire && !tr.Mandatory && !tr.Removed {
				p.hasDeferredUnaryDrain = true
				break
			}
		}
	}

	newGen := p.s.newGeneration(p.Handlers, snapshots, p.GenID)
	if pacingPublished {
		p.adoptPublishedConfig()
		state := p.runtimeState(p.GenID)
		commitPacingPublications(pacingPublications, func() {
			commitSubpoolConfigurations(subpoolPublications, func() {
				p.publishGuard.publishHandlers(p.s, newGen)
				p.s.storeRuntimeState(state)
			})
		})
	} else {
		p.publishGuard.publishHandlers(p.s, newGen)
	}
	releaseGuard()
	guardReleased = true
	releasePacingPublications(pacingPublications)
	releaseSubpoolConfigurations(subpoolPublications)
	p.waitEntryRetirements = p.s.exchanges.PublishGeneration(prevGenID, p.GenID, transitions)
	if !pacingPublished {
		p.adoptPublishedConfig()
		p.publishRuntimeState()
	}

	if prevGen != nil {
		genID := prevGen.genID
		p.s.retireGen(prevGen, func() {
			if retirePrev != nil {
				retirePrev()
			}
		}, func() {
			p.s.retireRedactionGen(genID)
		}, func() {
			p.s.retireRedactionForGen(genID)
		})
	} else if retirePrev != nil {
		retirePrev()
	}
	return retirePrev, nil
}

func (p *ReloadPlan) adoptPublishedConfig() {
	if p.nextAccessFiles != nil {
		p.s.loadedAccessFiles = p.nextAccessFiles
	}
	p.s.cfg = p.Candidate.Effective
	p.s.rawCfg = p.Candidate.Raw
	p.PreparedAdmin.Commit()
}

func downloadPolicy(cfg *config.Config) *downloadbudget.Policy {
	if cfg == nil || cfg.DownloadPacing == nil || !cfg.DownloadPacing.Enabled {
		return nil
	}
	return &downloadbudget.Policy{Rate: cfg.DownloadPacing.RateBytesPerSecond, Burst: cfg.DownloadPacing.BurstBytes}
}

func sameDownloadPolicy(a, b *downloadbudget.Policy) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// FinalizeRuntimeState republishes the runtime snapshot after listener
// activation and retirement have settled. This ensures LiveSnapshot reflects
// the actually bound listener set rather than the pre-activation state.
func (p *ReloadPlan) FinalizeRuntimeState() {
	p.listenersFinalized = true
	p.publishRuntimeState()
}

// RetirePreparedRuntime releases whatever the committed PreparedRuntime
// components replaced. It must be called only after Publish has succeeded; it
// runs asynchronously, bounded by the configured shutdown timeout, so a slow
// or hung retirement can never block the next reload or process shutdown.
func (p *ReloadPlan) RetirePreparedRuntime() {
	if p.Runtime == nil {
		return
	}
	s := p.s
	// Read the grace period synchronously, on the caller's goroutine: s.cfg
	// is not safe for a detached goroutine to read concurrently with a later
	// reload's Publish (mirrors retireGen's own grace := s.shutdownTimeout()).
	grace := s.shutdownTimeout()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), grace)
		defer cancel()
		p.PreparedAdmin.Retire(ctx)
		p.Runtime.Retire(ctx)
	}()
}

// publishRuntimeState captures s.cfg, s.rawCfg, the current handler generation,
// and the currently bound listener set into an immutable runtimeState and
// stores it atomically. Callers must not mutate the configs after publication.
func (p *ReloadPlan) publishRuntimeState() {
	var gen uint64
	if g := p.s.handlers.Load(); g != nil {
		gen = g.genID
	}
	p.s.storeRuntimeState(p.runtimeState(gen))
}

func (p *ReloadPlan) runtimeState(gen uint64) *runtimeState {
	if p.EffectiveVersion == "" {
		p.EffectiveVersion = p.s.versions.Config(p.s.cfg)
	}
	state := &runtimeState{
		PluginModules:     p.s.loadedPluginModuleDigests(),
		handlerInputs:     p.s.loadedHandlerInputs(),
		authEvidence:      p.s.loadedAuthEvidence(),
		EffectiveVersion:  p.EffectiveVersion,
		EffectiveConfig:   p.s.cfg,
		RawConfig:         p.s.rawCfg,
		Listeners:         p.s.boundListenerSnapshot(),
		listenersChanging: !p.listenersFinalized && p.listenerSetChanging(),
		Generation:        gen,
		newActivation:     p.newActivation,
	}
	p.newActivation = false
	return state
}

func (p *ReloadPlan) listenerSetChanging() bool {
	if len(p.oldAddrs) != len(p.newAddrs) {
		return true
	}
	for addr := range p.oldAddrs {
		if _, kept := p.newAddrs[addr]; !kept {
			return true
		}
	}
	return false
}

// Activate releases the staged TCP listeners to accept connections. It must be
// called after Publish so connections draining from the backlog see the new
// handler generation immediately.
func (p *ReloadPlan) Activate() error {
	start := time.Now()
	defer func() { p.phaseDurations["activate"] = time.Since(start) }()
	for _, entry := range p.stagedListeners {
		p.s.startServing(entry)
	}
	return nil
}

// RetireRemovedListeners stops listeners whose addresses are no longer in the
// effective config and removes them from s.listeners.
func (p *ReloadPlan) RetireRemovedListeners() {
	start := time.Now()
	defer func() { p.phaseDurations["retire"] = time.Since(start) }()
	for addr := range p.oldAddrs {
		if _, kept := p.newAddrs[addr]; !kept {
			p.s.removeListener(addr)
			p.s.log.Info("reload: removed listener", "addr", addr)
		}
	}
}

// PostCommit applies dynamic side effects that must only run on a committed
// reload: log level, GOMAXPROCS, RBAC policy update, and stream-proxy reload.
// It returns admin- and stream-specific errors separately so the server can
// report them in distinct ReloadResult subsystems.
func (p *ReloadPlan) PostCommit() (adminErr, streamErr error) {
	start := time.Now()
	defer func() { p.phaseDurations["post_commit"] = time.Since(start) }()
	p.s.reportCRLNextUpdates()
	if p.s.OnReloaded != nil {
		adminErr, streamErr = p.s.OnReloaded(p.Candidate.Effective)
	}
	if p.s.OnStreamReloaded != nil && streamErr == nil {
		streamErr = p.s.OnStreamReloaded(p.Candidate.Effective, p.activation)
	}
	return adminErr, streamErr
}

// Abort releases every candidate resource owned by the plan. It is safe to
// call after any phase before Publish and is a no-op after Publish.
func (p *ReloadPlan) Abort() {
	if p.published {
		return
	}
	releasePacingPublications(p.pacingPublications)
	p.pacingPublications = nil
	releaseSubpoolConfigurations(p.pacingSubpoolPublications)
	p.pacingSubpoolPublications = nil
	if p.handlerAbort != nil {
		p.handlerAbort()
	}
	p.PreparedAdmin.Abort()
	p.Runtime.Abort()
	for _, entry := range p.stagedListeners {
		_ = entry.ln.Close()
		if entry.h3 != nil {
			_ = entry.h3.Close(context.Background())
		}
	}
	p.stagedListeners = nil
}
