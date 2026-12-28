// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

// Package server owns the network listeners and HTTP serving lifecycle,
// including hot configuration reload without dropping in-flight connections.
package server

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"jul/internal/backendtls"
	"jul/internal/background"
	"jul/internal/cachemeta"
	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/inspection"
	"jul/internal/lifecycle"
	"jul/internal/logthrottle"
	"jul/internal/middleware"
	"jul/internal/redact"
	"jul/internal/reqdeadline"
	"jul/internal/respwriter"
	"jul/internal/streamevidence"
	"jul/internal/upstream"
	"jul/internal/versionid"
	"jul/internal/waf"
)

// ReloadSource identifies which mechanism requested a configuration reload.
type ReloadSource int

const (
	// ReloadSourceSIGHUP is a manual Unix signal reload.
	ReloadSourceSIGHUP ReloadSource = iota
	// ReloadSourceFileWatch is an automatic reload triggered by a change to
	// the on-disk configuration file.
	ReloadSourceFileWatch
	// ReloadSourceAdmin is an explicit reload triggered through the admin API.
	ReloadSourceAdmin
)

// String returns the lowercase name of the reload source for metric labels.
func (s ReloadSource) String() string {
	switch s {
	case ReloadSourceSIGHUP:
		return "sighup"
	case ReloadSourceFileWatch:
		return "watch"
	case ReloadSourceAdmin:
		return "admin"
	default:
		return "unknown"
	}
}

// ReloadRequest is a typed reload event. It carries the candidate for admin
// apply paths so the exact preflight-resolved candidate is tied to the event
// that publishes it (R9-02). File-watch and SIGHUP events carry a nil
// Candidate and the live reload falls back to loading from the source.
//
// For correlated results, callers may set ID, Deadline, and Result. ID is
// returned verbatim in ReloadResult. Deadline bounds the pre-publish phases;
// a zero deadline means no per-request bound. Result is a buffered channel
// with capacity one; the server sends the ReloadResult non-blockingly.
type ReloadRequest struct {
	ID        string
	Source    ReloadSource
	Candidate *config.Candidate
	// PreparedAdmin is the immutable admin-auth artifact built from Candidate
	// before persistence. Managed reloads install this exact artifact at Publish.
	PreparedAdmin *PreparedCommit
	// ExpectedGeneration and ExpectedServingVersion bind effective authorization
	// to the live handler generation and policy observed by the caller.
	ExpectedGeneration     uint64
	ExpectedServingVersion string
	// AuthGeneration is the effective auth generation observed during handler
	// authorization. ValidateAuthGeneration rechecks it before Publish.
	AuthGeneration         string
	ValidateAuthGeneration func(string) bool
	// RawDigest, when non-empty, is the SHA-256 of the raw configuration bytes
	// that Candidate represents. It lets the server reject a stale candidate
	// if the on-disk file has changed since the candidate was injected.
	RawDigest [32]byte
	// Deadline bounds the pre-publish preparation work. A zero value means no
	// per-request deadline; the process context governs cancellation.
	Deadline time.Time
	// Result receives the structured outcome of this reload. When non-nil the
	// server sends the result once, non-blockingly, after the reload finishes.
	Result chan<- ReloadResult
	// Finalized is closed by a managed coordinator after it has consumed Result
	// and completed any required disk restoration. The server waits for it before
	// processing another reload so a rejected candidate cannot be reloaded from
	// disk during the restoration window.
	Finalized <-chan struct{}
	// KeepOpenEntries lists the entry route_ids or canonical coordinates whose
	// open exchanges the operator requested to keep open on an uncertain-only
	// change (SD-09, ADR 0026 #642 amendment). Mandatory tightenings,
	// withdrawals, and removals always override this list.
	CacheCutover         string
	KeepOpenEntries      []string
	TLSNameReviewRoute   string
	GRPCMappingReview    bool
	PluginRevisionReview *PluginModuleChange
	// AdminErr, when set by the caller, is reported as a failed admin
	// subsystem in the reload result. The app layer uses this to surface RBAC
	// policy update failures independently of stream-proxy reload status.
}

// PreparedCommit is a no-fail commit artifact built before Publish. Commit
// installs immutable prepared state; Abort releases it when preparation fails.
type PreparedCommit struct {
	// ExternalInputsChanged marks a prepared resource change not visible in
	// the effective config, such as a same-path admin certificate rotation.
	ExternalInputsChanged bool
	commitFn              func()
	abortFn               func()
	retireFn              func(context.Context)
	once                  sync.Once
	retireOnce            sync.Once
	committed             atomic.Bool
}

// NewPreparedCommit creates an exactly-once prepared artifact without a
// post-Publish resource retirement.
func NewPreparedCommit(commit, abort func()) *PreparedCommit {
	return NewPreparedCommitWithRetire(commit, abort, nil)
}

// NewPreparedCommitWithRetire creates a prepared admin artifact whose retired
// resource is drained by ReloadPlan's existing bounded retirement phase.
func NewPreparedCommitWithRetire(commit, abort func(), retire func(context.Context)) *PreparedCommit {
	return &PreparedCommit{commitFn: commit, abortFn: abort, retireFn: retire}
}

// Commit installs the prepared artifact exactly once.
func (p *PreparedCommit) Commit() {
	if p != nil {
		p.once.Do(func() {
			if p.commitFn != nil {
				p.commitFn()
			}
			p.committed.Store(true)
		})
	}
}

// Abort releases the prepared artifact exactly once without installing it.
func (p *PreparedCommit) Abort() {
	if p != nil {
		p.once.Do(func() {
			if p.abortFn != nil {
				p.abortFn()
			}
		})
	}
}

// Retire runs post-Publish cleanup exactly once. It is a no-op for an aborted
// artifact and is intentionally separate from Commit so Publish cannot block on
// filesystem drain/close.
func (p *PreparedCommit) Retire(ctx context.Context) {
	if p == nil || !p.committed.Load() {
		return
	}
	p.retireOnce.Do(func() {
		if p.retireFn != nil {
			p.retireFn(ctx)
		}
	})
}

// HandlerFactory prepares a new handler generation for cfg without committing
// it. The returned genID uniquely identifies this generation for redaction
// retirement. The returned commitFn promotes staged resources (upstream pools,
// closers) to live, captures the generation-scoped pool snapshots from the now-
// live registry, and returns a retire callback for the previous generation. The
// returned abortFn discards staged resources, leaving the live generation
// untouched. The factory does not return a redact.State: the caller (the
// composition root for startup, ReloadPlan for reloads) owns the single
// candidate redaction state and installs it only at the publish boundary.
// Exactly one of commitFn or abortFn must be called; both release any lock held
// during the build so concurrent builds are serialised without holding a lock
// across the bind-attempt window. When commit or abort is nil (e.g. in tests),
// the caller may skip the call safely.
type HandlerFactory func(ctx context.Context, cfg *config.Config) (handlers map[string]http.Handler, genID uint64, commit func() (snapshots upstream.SnapshotMap, retirePrev func()), abort func(), err error)

// Server runs one http.Server per unique listen address and coordinates
// graceful shutdown and configuration reload.
type Server struct {
	// NativeGRPC is set once by the composition root, before Run.
	NativeGRPC         *streamevidence.Store
	grpcPoolGeneration atomic.Uint64

	versions *versionid.Context
	log      *slog.Logger
	source   config.Source                               // reload source; nil disables reload
	validate func(context.Context, *config.Config) error // validation applied before swapping
	factory  HandlerFactory

	// ConnStateHook, when set, is installed as http.Server.ConnState on every
	// listener so the composition root can observe connection lifecycle (for
	// example a metrics gauge) without this package importing observability.
	ConnStateHook func(net.Conn, http.ConnState)

	// ACME, when set, supplies certificates for listeners whose server blocks
	// enable ACME and answers HTTP-01 challenges. It is built and set once by
	// the composition root before Run; nil means static-file TLS only.
	ACME ACMEManager
	// Inspection is the process-owned governor whose candidate limits publish
	// in the same reload transaction as the handler generation.
	Inspection *inspection.Governor
	// DownloadBudget is the process-owned response-body pacing manager.
	DownloadBudget *downloadbudget.Manager
	// UploadBudget is the independent process-owned request-body pacing
	// manager. Its selections wrap download selections (lock order).
	UploadBudget *downloadbudget.Manager
	// DownloadSubpools and UploadSubpools own the process-wide aggregate
	// parent and the generation-published named child buckets for each
	// independent direction.
	DownloadSubpools *downloadbudget.SubpoolManager
	UploadSubpools   *downloadbudget.SubpoolManager

	// HTTP3ConnHook, when set, is invoked with +1 when an HTTP/3 (QUIC)
	// connection opens and -1 when it closes, so the composition root can track
	// a gauge without this package importing observability. It is only consulted
	// in builds compiled with the http3 tag.
	HTTP3ConnHook func(int64)

	// AltSvcTransitionHook, when set, is invoked with the bounded destination
	// state ("advertise" or "clear", never "none") every time server code
	// explicitly sets a listener's Alt-Svc advertisement, so the composition
	// root can count activation/degradation events without this package
	// importing observability (#161). This includes an ordinary hot-reload
	// max-age refresh (still "advertise": the listener was already advertising
	// and continues to) as well as a genuine transition (activation success,
	// activation/runtime failure, cold-restart-disabled) — it is a bounded
	// count of Set operations, not a state-change edge detector. No address,
	// port or max-age value is ever passed — only the fixed, low-cardinality
	// destination state.
	AltSvcTransitionHook func(to string)

	// MTLSResultHook, when set, is invoked once per mutual-TLS handshake that
	// presents a client certificate which passed CA-chain verification, with
	// "verified" or "rejected" (rejected covers a revoked serial or a
	// disallowed SAN). It lets the composition root count handshakes without
	// this package importing observability. Handshakes that fail CA-chain
	// verification are rejected by the stdlib before this hook and are not
	// reported here.
	MTLSResultHook func(result string)
	// CRLNextUpdateHook, when set, receives after startup and every reload the
	// earliest client-CRL NextUpdate per listen address (zero: none set).
	CRLNextUpdateHook    func(map[string]time.Time)
	TransportRetiredHook func(mode string)

	// OnReloaded, when set, is invoked after the new HTTP handlers are live
	// (handler swap and listener changes committed). It applies side-effects that
	// must not run on an aborted reload: log-level changes, GOMAXPROCS, RBAC
	// policy update, and the stream-proxy config update. Errors are reported as
	// a degraded reload result but do not roll back the handler swap.
	//
	// The returned adminErr and streamErr are reported separately in
	// ReloadResult.Admin and ReloadResult.Stream so RBAC policy failures do
	// not mask stream-proxy status.
	OnReloaded func(*config.Config) (adminErr, streamErr error)
	// L4 post-commit results are bound to the activation that requested them.
	OnStreamReloaded  func(*config.Config, uint64) error
	OnStreamUnchanged func(previous, current uint64)
	// PrepareAdmin builds immutable admin-auth state before Publish. Managed
	// reloads supply their already-prepared artifact on ReloadRequest; other
	// reload sources invoke this hook during ReloadPlan.Prepare.
	PrepareAdmin func(config.AdminConfig) (*PreparedCommit, error)
	// AdminTLSInputsUnchanged proves that the candidate admin certificate/key
	// content matches the provider currently installed by the admin listener.
	// It is consulted only for an otherwise semantic no-op; nil fails closed.
	AdminTLSInputsUnchanged func(config.AdminConfig) bool
	// AdminRuntimeHealthy proves that the admin runtime's own live resources —
	// the durable audit sink and the plugin-upload directory — are currently
	// usable for cfg. It is consulted only for an otherwise semantic no-op, and
	// only when cfg configures one of those resources; nil fails closed. This
	// keeps a no-op reload from skipping PrepareAdminRuntime's repair attempt
	// when a resource's live state, not its configuration, has changed (e.g. an
	// unopenable audit-log path became writable again without any config edit).
	AdminRuntimeHealthy func(config.AdminConfig) bool
	// PluginModulesUnchanged proves that the candidate's WASM modules resolve to
	// exactly the bytes the serving generation compiled (#429). It is consulted
	// only for an otherwise semantic no-op; nil leaves path-backed modules
	// opaque, which fails closed.
	PluginModulesUnchanged func(map[string]config.PluginConfig) bool
	// PluginModuleChanges returns, once, the module content-identity changes
	// published by generation genID, for the reload result.
	PluginModuleChanges func(genID uint64) []PluginModuleChange
	// CacheCutoverResult returns only the outcome belonging to this publication.
	CacheCutoverResult func(genID uint64) *cachemeta.CutoverResult
	// WAFSourceDigests returns the engine-owned external source digests of the
	// compiled global and per-location WAF policies for generation genID (#642, #563).
	WAFSourceDigests func(genID uint64) (string, map[[2]int]string)
	// WAFVerificationPublication projects the installed WAF identity for a newly published generation.
	WAFVerificationPublication func(generation uint64, cfg *config.Config) *waf.InstalledVerification
	// InspectionRequirement returns generation genID's route-aware minimum
	// inspection budget and the route that needs it (ADR 0032 §7).
	InspectionRequirement func(genID uint64) (minimum uint64, route string, ok bool)

	// OnReloadStart, when set, is invoked at the beginning of every reload
	// transaction so the composition root can increment an in-progress gauge.
	// It must be paired with OnReloadComplete (which decrements).
	OnReloadStart func()

	// OnReloadComplete, when set, is invoked once per reload transaction
	// immediately after the ReloadResult is finalized and stored. It is called
	// for every outcome (applied_live, applied_degraded, no_change,
	// not_applied, etc.) so
	// the composition root can update Prometheus counters and gauges without this
	// package importing observability. source, outcome, and durationMs mirror the
	// corresponding ReloadResult fields.
	OnReloadComplete func(source, outcome string, durationMs int64)

	// OnReloadResult, when set, is invoked alongside OnReloadComplete and
	// receives the full ReloadResult including PhaseDurations and TimedOut.
	// It is used by the composition root to observe per-phase timing and
	// timeout counts without this package importing observability.
	OnReloadResult func(ReloadResult)

	// OnInitialGenerationReady, when set, is invoked exactly once after all
	// startup listeners have bound successfully and the initial handler
	// generation is live. It fires only on a successful startup, so it is safe
	// for the composition root to clear or reconcile recovery state that
	// requires the data plane to have adopted the configuration. On any startup
	// failure (build error, bind error) this hook is never called and recovery
	// files are preserved.
	OnInitialGenerationReady func()

	lastReload atomic.Pointer[ReloadResult]
	// baseCtx is the process-level context stored during Run. It is used to
	// derive per-reload deadline contexts in doReload.
	baseCtx context.Context

	mu  sync.Mutex
	cfg *config.Config
	// rawCfg is the pre-expansion startup config used for restart-required
	// comparisons in doReload. It is never nil after construction when set
	// from serve.go; nil is accepted for tests that use literal (non-secret)
	// configs and don't need the raw-vs-raw comparison guarantee.
	rawCfg *config.Config
	// startupFP is the effective startup fingerprint captured from the
	// expanded config. Candidate fingerprints are compared against it to decide
	// whether a reload requires a process restart.
	startupFP lifecycle.Fingerprint
	listeners map[string]*listenerEntry // keyed by listen address
	handlers  atomic.Pointer[handlerGen]

	// runtimeState is the atomically-published coherent view of the server's
	// runtime state: effective config, raw config, bound listener metadata,
	// and current handler generation. It is published by Run after startup
	// binds and by ReloadPlan.Publish/FinalizeRuntimeState during reload, and
	// read by LiveSnapshot, so callers observe a consistent snapshot even when
	// reload runs concurrently (R10-02).
	runtimeState  atomic.Pointer[runtimeState]
	publicationMu sync.RWMutex
	publishing    atomic.Bool

	// redactMu guards redactGens, redactGenBases, and retiredRedaction. A generation is
	// registered when its handlers are published and retired after its
	// in-flight requests drain, so secrets are masked as long as any request
	// of that generation may still emit them (R7-02). Generations that do not
	// drain before the resource grace timeout move to retiredRedaction so the
	// secret union remains masked without blocking shutdown (R9-03).
	redactMu   sync.Mutex
	redactGens map[uint64]redact.State
	// redactGenBases retains the immutable redaction state captured when each
	// handler generation was built. A no-op replaces that generation's mutable
	// metadata overlay with base plus the current candidate, rather than
	// accumulating every historical no-op candidate indefinitely.
	redactGenBases   map[uint64]redact.State
	retiredRedaction redact.State // union of grace-expired generations

	exchanges         *respwriter.ExchangeRegistry
	loadedAccessFiles *LoadedAccessFiles

	wg       sync.WaitGroup
	serveErr chan error
}

// runtimeState is an immutable snapshot of the server's live runtime state.
// It is published atomically so readers (LiveSnapshot, preflight) observe a
// coherent view: the effective config, raw config, bound listener set, and
// handler generation all belong to the same logical moment.
type runtimeState struct {
	PluginModules    map[string]string
	handlerInputs    []LoadedHandlerInput
	authEvidence     map[string]RouteAuthEvidence
	EffectiveVersion string
	// EffectiveConfig is the expanded effective config currently being served.
	// Treat as read-only.
	EffectiveConfig *config.Config
	// RawConfig is the pre-expansion config corresponding to EffectiveConfig.
	// Treat as read-only.
	RawConfig *config.Config
	// Listeners is a copy of the bound listener metadata map.
	Listeners         map[string]BoundListenerInfo
	listenersChanging bool
	// Generation is the current handler generation ID.
	Generation uint64
	// ActivatedAt is when this generation and effective version began serving.
	// It is stamped after the handler swap, so a request record older than it
	// may belong to an earlier generation.
	ActivatedAt   time.Time
	ActivationID  uint64
	newActivation bool
	publishedAt   time.Time
	previous      ServingPublication
	wafInstalled  *waf.InstalledVerification
}

// ServingPublication identifies one installed activation, not a prepared
// handler generation. A failed candidate never becomes a publication.
type ServingPublication struct {
	Generation       uint64
	ActivationID     uint64
	At               time.Time
	EffectiveVersion string                     `json:"-"`
	WAF              *waf.InstalledVerification `json:"-"`
}

// storeRuntimeState publishes state, stamping when it began serving. A
// republication of the same generation and effective version, such as a
// listener-set refresh, keeps the earlier activation time.
func (s *Server) storeRuntimeState(state *runtimeState) {
	prev := s.runtimeState.Load()
	if prev != nil && prev.Generation == state.Generation {
		state.wafInstalled = prev.wafInstalled
	} else if s.WAFVerificationPublication != nil {
		state.wafInstalled = s.WAFVerificationPublication(state.Generation, state.EffectiveConfig)
	}
	same := prev != nil && !prev.ActivatedAt.IsZero() &&
		prev.Generation == state.Generation && prev.EffectiveVersion == state.EffectiveVersion
	if same {
		state.ActivatedAt = prev.ActivatedAt
	} else {
		state.ActivatedAt = time.Now()
	}
	if prev == nil {
		state.ActivationID = 1
		state.publishedAt = state.ActivatedAt
	} else if !same || state.newActivation {
		state.ActivationID = prev.ActivationID + 1
		state.publishedAt = state.ActivatedAt
		if same {
			state.publishedAt = time.Now()
		}
		state.previous = ServingPublication{Generation: prev.Generation, ActivationID: prev.ActivationID, At: prev.publishedAt, EffectiveVersion: prev.EffectiveVersion, WAF: prev.wafInstalled}
	} else {
		state.ActivationID = prev.ActivationID
		state.publishedAt, state.previous = prev.publishedAt, prev.previous
	}
	state.newActivation = false
	if g := s.handlers.Load(); g != nil && g.genID == state.Generation {
		g.activation.Store(state.ActivationID)
	}
	s.runtimeState.Store(state)
}

// Stamp the new handler before it can accept requests. Diagnostics fence the
// administrative snapshot separately; a request never borrows its activation
// from an independently loaded snapshot.
func (s *Server) publishHandlerGeneration(g *handlerGen) {
	activation := uint64(1)
	if prev := s.runtimeState.Load(); prev != nil {
		activation = prev.ActivationID + 1
	}
	g.activation.Store(activation)
	g.pacingPools = downloadbudget.GenerationPoolBindings{
		Download: s.DownloadSubpools.SnapshotBindings(),
		Upload:   s.UploadSubpools.SnapshotBindings(),
	}
	s.handlers.Store(g)
	s.grpcPoolGeneration.Store(g.genID)
}

// LastReload returns a copy of the most recent reload outcome. It returns nil
// if no reload has been attempted.
func (s *Server) LastReload() *ReloadResult {
	if p := s.lastReload.Load(); p != nil {
		cp := *p
		return &cp
	}
	return nil
}

// InjectCandidate is retained for compatibility but is no longer used by the
// typed reload request path (R9-02). Callers should send a ReloadRequest with
// Source == ReloadSourceAdmin and Candidate set.
func (s *Server) InjectCandidate(c *config.Candidate) {
	// No-op: typed ReloadRequest carries the candidate directly.
	_ = c
}

// candidateStillValid reports whether an injected admin candidate still
// matches the configuration currently persisted by the source. When the
// source has diverged from the candidate since preflight, the candidate is
// stale and must not be published (R9-02).
func (s *Server) candidateStillValid(req ReloadRequest) bool {
	if req.Candidate == nil || req.Candidate.Raw == nil || s.source == nil {
		return false
	}
	// If no digest was supplied, accept the candidate (legacy path).
	if req.RawDigest == [32]byte{} {
		return true
	}
	// Compare the raw persisted bytes against the digest captured at admin
	// write time. Canonical re-marshaling strips comments and formatting,
	// so two byte-for-byte different files can hash differently even when
	// their parsed config is identical (R11-03).
	currentBytes, err := s.source.ReadRaw()
	if err != nil {
		return false
	}
	return sha256Digest(currentBytes) == req.RawDigest
}

// handlerGen is one generation of the per-listen-address handler map plus the
// bookkeeping that lets the server close the generation's resources only after
// the requests that may be using them have drained. A reload installs a new
// generation atomically; the generation it replaces is retired once its
// in-flight requests finish (or a grace period elapses), so handler-owned
// resources (gRPC backend connections, WASM plugin runtimes, static-file
// directory handles) are never closed while an old request is still executing.
//
// A generation also owns the background work its requests started and that
// legitimately outlives them (today: cache stale revalidation). Such work holds
// a background lease, which is counted in the SAME in-flight counter, so a
// generation cannot retire while leased work is still using its handler tree.
type handlerGen struct {
	handlers    map[string]http.Handler
	snapshots   upstream.SnapshotMap
	pacingPools downloadbudget.GenerationPoolBindings
	genID       uint64
	activation  atomic.Uint64

	inflight   atomic.Int64
	retiring   atomic.Bool
	drained    chan struct{}
	drainOnce  sync.Once
	retire     func()
	retireOnce sync.Once

	// accessSets are the listener handlers' retirable access sinks, reserved
	// together with each request's pin on this generation.
	accessSets []*middleware.AccessSinkSet

	// bg leases this generation's background operations. Its contexts descend
	// from the process context, so shutdown cancels them; each operation is
	// additionally bounded by the retirement grace so it can never outlive the
	// forced teardown of the resources it uses.
	bg *background.Group
}

func newHandlerGen(parent context.Context, grace time.Duration, handlers map[string]http.Handler, snapshots upstream.SnapshotMap, genID uint64) *handlerGen {
	g := &handlerGen{handlers: handlers, snapshots: snapshots, genID: genID, drained: make(chan struct{})}
	for _, h := range handlers {
		if r, ok := h.(middleware.AccessReserver); ok {
			if set := r.AccessSinks(); set != nil && !slices.Contains(g.accessSets, set) {
				g.accessSets = append(g.accessSets, set)
			}
		}
	}
	g.bg = background.NewGroup(parent, background.GroupOptions{
		Generation:   genID,
		MaxOperation: grace,
		Admit:        g.admitBackground,
		Done:         g.release,
	})
	return g
}

// admitBackground registers a background operation against this generation's
// in-flight count. It mirrors acquireGen's ordering — increment, then read the
// retiring flag — but it does not retry on another generation: background work
// belongs to the generation whose handler tree it captured, so a retiring
// generation must refuse it rather than hand it to a newer one.
func (g *handlerGen) admitBackground() bool {
	g.inflight.Add(1)
	if g.retiring.Load() {
		g.release()
		return false
	}
	return true
}

// newGeneration builds a handler generation whose background lease is rooted in
// the process context and bounded by the same grace the retirement path uses,
// so a leased operation can never outlive the forced teardown of the resources
// it holds open.
func (s *Server) newGeneration(handlers map[string]http.Handler, snapshots upstream.SnapshotMap, genID uint64) *handlerGen {
	return newHandlerGen(s.baseCtx, s.shutdownTimeout(), handlers, snapshots, genID)
}

// Acquire implements background.Lease.
func (g *handlerGen) Acquire(src context.Context, op background.Operation) (context.Context, func(), bool) {
	return g.bg.Acquire(src, op)
}

// Generation implements background.Lease.
func (g *handlerGen) Generation() uint64 { return g.genID }

// release marks an in-flight request against this generation done. The request
// generation has drained so its resources can be closed.
func (g *handlerGen) release() {
	if g.inflight.Add(-1) == 0 && g.retiring.Load() {
		g.drainOnce.Do(func() { close(g.drained) })
	}
}

// doRetire closes the generation's resources exactly once. It first cancels the
// generation's background lease group so no leased operation can still be
// touching a resource that is about to close.
func (g *handlerGen) doRetire() bool {
	retired := false
	g.retireOnce.Do(func() {
		if g.bg != nil {
			g.bg.Cancel()
		}
		if g.retire != nil {
			g.retire()
		}
		retired = true
	})
	return retired
}

// listenerEntry tracks a bound listener and its hot-reloadable TLS provider.
type listenerEntry struct {
	addr             string
	boundAddr        string
	httpd            *http.Server
	ln               net.Listener
	connLimiter      *dynamicConnLimiter  // stable listener-lifetime admission cap
	provider         *DynamicCertProvider // nil for plain HTTP
	tlsCheckAddr     netip.AddrPort
	h3               h3Listener // nil unless HTTP/3 is enabled and compiled in
	boundFingerprint string     // listenerBindFingerprint at bind time, for rotation detection
	// certFingerprint is tlsIdentityFingerprint of the currently live,
	// file-backed certificate provider (empty for plain HTTP, ACME, or no
	// provider yet). It is read and written only from the single serial
	// reload loop (prepareCertRotation during Prepare, certRotationComponent
	// during Publish's commit), so no additional synchronization is needed
	// beyond that serialization (#100).
	certFingerprint string
	// clientAuth is the live client-certificate policy of a TLS listener,
	// swapped at Publish (#486); clientAuthFP is mtlsConfigFingerprint of it.
	// Both follow certFingerprint's single-reload-loop discipline.
	clientAuth        *dynamicClientAuth
	clientAuthFP      string
	clientAuthHistory *clientAuthHistory
	// altSvc is the dynamic Alt-Svc advertisement state for this address
	// (#161); nil unless HTTP/3 is enabled here. It starts at its zero value
	// (AltSvcNone) until startServing's Activate call succeeds, and is
	// updated in place — never rebuilding the TCP/UDP listener — by a hot
	// alt_svc_max_age change (updateAltSvcState) or a live activation/accept
	// failure.
	altSvc *DynamicAltSvc
	// altSvcMaxAge is the max-age (seconds) computed at bind time, consulted
	// only by startServing's initial successful-activation transition to
	// AltSvcAdvertise; every later change goes through updateAltSvcState.
	altSvcMaxAge int
	h3Configured bool
	protocols    *listenerProtocolHistory
}

// BoundListenerInfo is a read-only summary of a bound HTTP listener, used by
// LiveSnapshot to expose the runtime listener state to preflight without
// handing out the full entry.
type BoundListenerInfo struct {
	Addr string
	// BoundAddr is the local TCP socket address, including an OS-assigned port.
	BoundAddr   string
	Fingerprint string
	TLSEnabled  bool
	// H3 is true when a QUIC listener was installed on this address.
	H3 bool
	// H3Degraded is true when HTTP/3 was configured here but activation or
	// the accept loop failed; Alt-Svc is cleared for this address until the
	// process restarts (#161; no automatic recovery is attempted).
	H3Degraded bool
	// AltSvcMode is the bounded, secret-free current Alt-Svc advertisement
	// state: "none", "advertise", or "clear" (#161). No address, port, or
	// max-age value is ever a metric label, but this status field is safe to
	// expose under the same policy as other authenticated status detail.
	AltSvcMode        string
	certProvider      *certProviderHolder
	tlsCheckAddr      netip.AddrPort
	clientAuth        *clientAuthBundle
	clientAuthHistory *clientAuthHistory
	connLimiter       *dynamicConnLimiter
	quic              h3Listener
	altSvc            *DynamicAltSvc
	h3Configured      bool
	protocols         *listenerProtocolHistory
}

// LiveSnapshot is a point-in-time, read-only view of the running server's
// listener state. It is used by the admin apply preflight so that bind probes,
// rebind checks, and restart-required classification are evaluated against
// the live runtime instead of the on-disk config (R9-04, R9-13).
type LiveSnapshot struct {
	// PluginModules captures the exact generation-owned compiled module digests
	// alongside EffectiveConfig. Callers must treat the map as read-only.
	PluginModules map[string]string
	// BackendTLSMatches compares freshly resolved policy inputs to the ones
	// actually installed for a stable route in this snapshot.
	BackendTLSMatches  func(routeID, fingerprint string, roots *x509.CertPool) bool
	BackendTLSEvidence func(routeID string) *backendtls.TransportEvidence
	// AuthEvidence resolves the installed decision owner by stable route ID.
	AuthEvidence func(routeID string) RouteAuthEvidence
	// GRPCDescriptorMatches identifies the descriptors loaded for a stable route.
	GRPCDescriptorMatches func(routeID, digest string) bool

	// EffectiveVersion is keyed in the server's immutable version context.
	EffectiveVersion string
	// EffectiveConfig is the server's current effective config. Callers must
	// treat it as read-only.
	EffectiveConfig *config.Config

	// RawConfig is the server's current pre-expansion config. Callers must
	// treat it as read-only.
	RawConfig *config.Config

	// Listeners maps bound address -> bound listener metadata. Only addresses
	// currently accepting connections are present.
	Listeners map[string]BoundListenerInfo

	// ListenersChanging is true from publication of a changed address set
	// until listener activation and retirement have been finalized.
	ListenersChanging bool

	// Generation is the server's current handler generation ID. It lets the
	// admin layer detect whether an asynchronous reload occurred while the
	// snapshot was being prepared.
	Generation uint64

	// Exchanges is the process-lifetime active exchange and upgrade registry (#642).
	Exchanges  *respwriter.ExchangeRegistry
	NativeGRPC *streamevidence.Store

	// ActivatedAt is when Generation and EffectiveVersion began serving. A
	// request recorded before it cannot be attributed to this snapshot.
	ActivatedAt time.Time
	// ActivationID distinguishes process-local publications even if an earlier
	// effective version is later restored.
	ActivationID uint64
	// PublishedAt and PreviousPublication refer to activations, including
	// publications that reused the same handlers and effective version.
	PublishedAt         time.Time
	PreviousPublication ServingPublication
}

// ReadPoolHealth reads a named pool from the same generation snapshot that
// handlers use. A publication racing this read invalidates its fence.
func (s *Server) ReadPoolHealth(generation uint64, key upstream.PoolSnapshotKey, limit int) (upstream.PoolHealth, bool, func() bool) {
	return s.readPoolHealth(generation, key, limit, (*upstream.PoolSnapshot).ReadHealth)
}

func (s *Server) ReadDiscoveryHealth(generation uint64, key upstream.PoolSnapshotKey, limit int) (upstream.PoolHealth, bool, func() bool) {
	return s.readPoolHealth(generation, key, limit, (*upstream.PoolSnapshot).ReadDiscoveryHealth)
}

func (s *Server) readPoolHealth(generation uint64, key upstream.PoolSnapshotKey, limit int, read func(*upstream.PoolSnapshot, int) (upstream.PoolHealth, func() bool)) (upstream.PoolHealth, bool, func() bool) {
	g := s.handlers.Load()
	current := func() bool { return s.handlers.Load() == g }
	if g == nil || g.genID != generation {
		return upstream.PoolHealth{}, false, func() bool { return false }
	}
	pool := g.snapshots[key]
	if pool == nil {
		return upstream.PoolHealth{}, false, current
	}
	health, membership := read(pool, limit)
	return health, true, func() bool { return current() && membership() }
}

// Exchanges returns the server's active exchange and upgrade registry.
func (s *Server) Exchanges() *respwriter.ExchangeRegistry {
	if s == nil {
		return nil
	}
	return s.exchanges
}

// LiveSnapshot returns a read-only snapshot of the server's currently bound
// listeners and effective config. The snapshot is published atomically by
// ReloadPlan.Publish, so readers observe a coherent runtime state even when
// a reload is in progress (R10-02).
func (s *Server) LiveSnapshot() LiveSnapshot {
	if rs := s.runtimeState.Load(); rs != nil {
		return LiveSnapshot{
			EffectiveConfig:       rs.EffectiveConfig,
			PluginModules:         copyPluginModuleDigests(rs.PluginModules),
			BackendTLSMatches:     rs.backendTLSMatches,
			BackendTLSEvidence:    rs.backendTLSEvidence,
			AuthEvidence:          rs.routeAuthEvidence,
			GRPCDescriptorMatches: rs.grpcDescriptorMatches,
			EffectiveVersion:      rs.EffectiveVersion,
			RawConfig:             rs.RawConfig,
			Listeners:             copyListenerMap(rs.Listeners),
			ListenersChanging:     rs.listenersChanging,
			Generation:            rs.Generation,
			NativeGRPC:            s.NativeGRPC,
			Exchanges:             s.exchanges,
			ActivatedAt:           rs.ActivatedAt,
			ActivationID:          rs.ActivationID,
			PublishedAt:           rs.publishedAt,
			PreviousPublication:   rs.previous,
		}
	}
	return LiveSnapshot{Listeners: map[string]BoundListenerInfo{}, Exchanges: s.exchanges}
}

// TryPinServingPublication prevents a serving publication until the caller
// releases its pin. Never wait here: reload publication can take cache locks.
func (s *Server) TryPinServingPublication() (release func()) {
	if !s.publicationMu.TryRLock() {
		return nil
	}
	return s.publicationMu.RUnlock
}

func (s *Server) beginServingPublication() func() {
	s.publicationMu.Lock()
	s.publishing.Store(true)
	return func() {
		s.publishing.Store(false)
		s.publicationMu.Unlock()
	}
}

// RawConfigForGeneration returns the current immutable declaration only when
// it still belongs to the supplied serving handler generation.
func (s *Server) RawConfigForGeneration(generation uint64) *config.Config {
	if state := s.runtimeState.Load(); state != nil && state.Generation == generation {
		return state.RawConfig
	}
	return nil
}

// publishRuntimeStateDirect atomically publishes a runtimeState from the
// server's current fields. It is used by Run before serving begins.
func (s *Server) publishRuntimeStateDirect(gen uint64) {
	s.publishBoundRuntimeState(gen, false)
}

func (s *Server) publishBoundRuntimeState(gen uint64, listenersChanging bool) {
	s.storeRuntimeState(&runtimeState{
		PluginModules:     s.loadedPluginModuleDigests(),
		handlerInputs:     s.loadedHandlerInputs(),
		authEvidence:      s.loadedAuthEvidence(),
		EffectiveConfig:   s.cfg,
		EffectiveVersion:  s.versions.Config(s.cfg),
		RawConfig:         s.rawCfg,
		Listeners:         s.boundListenerSnapshot(),
		listenersChanging: listenersChanging,
		Generation:        gen,
	})
}

func (s *Server) loadedHandlerInputs() []LoadedHandlerInput {
	if s.loadedAccessFiles == nil {
		return nil
	}
	return s.loadedAccessFiles.handlerInputs
}

func (s *Server) loadedAuthEvidence() map[string]RouteAuthEvidence {
	if s.loadedAccessFiles == nil {
		return nil
	}
	return s.loadedAccessFiles.authEvidence
}

func (rs *runtimeState) routeAuthEvidence(routeID string) RouteAuthEvidence {
	return rs.authEvidence[routeID]
}

func (rs *runtimeState) backendTLSMatches(routeID, fingerprint string, roots *x509.CertPool) bool {
	matched := false
	for _, input := range rs.handlerInputs {
		if input.RouteID != routeID {
			continue
		}
		if routeID == "" || matched || input.Identity != "tls:"+fingerprint || !input.RootCAs.Equal(roots) {
			return false
		}
		matched = true
	}
	return matched
}

func (rs *runtimeState) backendTLSEvidence(routeID string) *backendtls.TransportEvidence {
	if routeID == "" {
		return nil
	}
	var found *backendtls.TransportEvidence
	for _, input := range rs.handlerInputs {
		if input.TLSRouteID != routeID {
			continue
		}
		if found != nil || input.TLSEvidence == nil {
			return nil
		}
		found = input.TLSEvidence
	}
	return found
}

func (rs *runtimeState) grpcDescriptorMatches(routeID, digest string) bool {
	if routeID == "" || len(digest) != 64 {
		return false
	}
	found := false
	for _, in := range rs.handlerInputs {
		if in.RouteID != routeID {
			continue
		}
		if found || !strings.HasSuffix(in.Identity, ";descriptors:"+digest) {
			return false
		}
		found = true
	}
	return found
}

func copyPluginModuleDigests(src map[string]string) map[string]string {
	out := make(map[string]string, len(src))
	for name, digest := range src {
		out[name] = digest
	}
	return out
}

func (s *Server) loadedPluginModuleDigests() map[string]string {
	if s.loadedAccessFiles == nil {
		return nil
	}
	return copyPluginModuleDigests(s.loadedAccessFiles.pluginDigestByName)
}

func copyListenerMap(src map[string]BoundListenerInfo) map[string]BoundListenerInfo {
	out := make(map[string]BoundListenerInfo, len(src))
	for addr, info := range src {
		if info.altSvc != nil {
			state := info.altSvc.snapshot()
			info.AltSvcMode, info.H3Degraded = altSvcModeString(state.mode), state.failure != ""
		}
		out[addr] = info
	}
	return out
}

func copyListenerMapFromEntries(src map[string]*listenerEntry) map[string]BoundListenerInfo {
	out := make(map[string]BoundListenerInfo, len(src))
	for addr, e := range src {
		state := e.altSvc.snapshot()
		var certificate *certProviderHolder
		var clientAuth *clientAuthBundle
		if e.provider != nil {
			certificate = e.provider.current.Load()
		}
		if e.clientAuth != nil {
			clientAuth = e.clientAuth.current.Load()
		}
		out[addr] = BoundListenerInfo{
			Addr:              addr,
			BoundAddr:         e.boundAddr,
			Fingerprint:       e.boundFingerprint,
			TLSEnabled:        e.provider != nil,
			H3:                e.h3 != nil,
			H3Degraded:        state.failure != "",
			connLimiter:       e.connLimiter,
			quic:              e.h3,
			altSvc:            e.altSvc,
			h3Configured:      e.h3Configured,
			protocols:         e.protocols,
			AltSvcMode:        altSvcModeString(state.mode),
			certProvider:      certificate,
			tlsCheckAddr:      e.tlsCheckAddr,
			clientAuth:        clientAuth,
			clientAuthHistory: e.clientAuthHistory,
		}
	}
	return out
}

// New creates a Server. source and validate may be nil to disable reload.
// rawStartupCfg is the pre-expansion configuration at process startup; when
// non-nil it is used by doReload for restart-required comparison so that
// secret references (${env:...}) do not produce false restart signals. Pass
// nil from tests that use literal configuration values. startupFP is the
// authoritative effective startup fingerprint; when empty it is computed from
// cfg.
func New(cfg *config.Config, rawStartupCfg *config.Config, startupFP lifecycle.Fingerprint, log *slog.Logger, factory HandlerFactory, source config.Source, validate func(context.Context, *config.Config) error, contexts ...*versionid.Context) *Server {
	if len(startupFP.Values) == 0 {
		if expanded, _, _, err := config.Resolve(cfg); err == nil {
			startupFP = lifecycle.ComputeFingerprint(expanded)
		}
	}
	versions := versionid.Process()
	if len(contexts) > 0 && contexts[0] != nil {
		versions = contexts[0]
	}
	s := &Server{
		versions:          versions,
		log:               log,
		source:            source,
		validate:          validate,
		factory:           factory,
		cfg:               cfg,
		rawCfg:            rawStartupCfg,
		startupFP:         startupFP,
		listeners:         map[string]*listenerEntry{},
		redactGens:        make(map[uint64]redact.State),
		redactGenBases:    make(map[uint64]redact.State),
		exchanges:         respwriter.NewExchangeRegistry(),
		loadedAccessFiles: captureLoadedAccessFiles(cfg),
		serveErr:          make(chan error, 8),
	}
	s.storeRuntimeState(&runtimeState{EffectiveConfig: cfg, EffectiveVersion: versions.Config(cfg), RawConfig: rawStartupCfg, Listeners: map[string]BoundListenerInfo{}})
	return s
}

// Run binds all listeners, serves until ctx is cancelled, reloading on each
// receive from the reload channel, then drains in-flight requests within the
// configured shutdown timeout.
//
// initialRedaction is the redaction state for the startup candidate. The
// factory intentionally does not return redaction state (R9-01); it is passed
// separately so the initial generation's secrets remain masked for the
// process lifetime.
func (s *Server) Run(ctx context.Context, reload <-chan ReloadRequest, initialRedaction redact.State) error {
	s.baseCtx = ctx
	// The startup effective config is already resolved by the composition root
	// and passed as s.cfg. The factory receives the same candidate that will be
	// served, so there is no second secret resolution at startup (R7-05).
	handlers, genID, commit, abort, err := s.factory(config.WithRawConfig(ctx, s.rawCfg), s.cfg)
	if err != nil {
		return fmt.Errorf("build handlers: %w", err)
	}
	if err := s.publishStartupInspectionLimits(genID); err != nil {
		if abort != nil {
			abort()
		}
		return fmt.Errorf("inspection limits: %w", err)
	}
	var pacingPublications []*downloadbudget.Publication
	defer func() { releasePacingPublications(pacingPublications) }()
	var subpoolPublications []*downloadbudget.SubpoolConfiguration
	defer func() { releaseSubpoolConfigurations(subpoolPublications) }()
	for _, dir := range s.pacingDirections() {
		policy := dir.policy(s.cfg)
		if dir.pools != nil {
			if dir.manager == nil {
				if abort != nil {
					abort()
				}
				return fmt.Errorf("%s pacing: manager unavailable", dir.name)
			}
			parent, children, lending := dir.resolvedPoolConfig(s.cfg)
			configuration, err := dir.pools.PrepareConfigurationWithLending(parent, children, lending)
			if err != nil {
				if abort != nil {
					abort()
				}
				return fmt.Errorf("%s pacing subpools: %w", dir.name, err)
			}
			configuration.SetEnabled(policy != nil)
			subpoolPublications = append(subpoolPublications, configuration)
			publication, err := dir.manager.PreparePublication(ctx, nil)
			if err != nil {
				if abort != nil {
					abort()
				}
				return fmt.Errorf("%s pacing: %w", dir.name, err)
			}
			pacingPublications = append(pacingPublications, publication)
			continue
		}
		if policy == nil {
			continue
		}
		if dir.manager == nil {
			if abort != nil {
				abort()
			}
			return fmt.Errorf("%s pacing: manager unavailable", dir.name)
		}
		publication, err := dir.manager.PreparePublication(ctx, policy)
		if err != nil {
			if abort != nil {
				abort()
			}
			return fmt.Errorf("%s pacing: %w", dir.name, err)
		}
		pacingPublications = append(pacingPublications, publication)
	}
	snapshots, _ := commit() // promote the initial generation; retirePrev is nil at startup
	s.exchanges.SetInitialGeneration(genID)
	s.loadedAccessFiles = captureLoadedAccessFilesFromHandlers(s.cfg, handlers)
	if s.WAFSourceDigests != nil && s.loadedAccessFiles != nil {
		gDig, byLoc := s.WAFSourceDigests(genID)
		s.loadedAccessFiles.applyWAFDigests(gDig, byLoc)
	}
	s.registerRedactionGen(genID, initialRedaction)
	newGen := s.newGeneration(handlers, snapshots, genID)
	commitPacingPublications(pacingPublications, func() {
		commitSubpoolConfigurations(subpoolPublications, func() { s.publishHandlerGeneration(newGen) })
	})
	releasePacingPublications(pacingPublications)
	releaseSubpoolConfigurations(subpoolPublications)

	addrs := uniqueListenAddrs(s.cfg.Servers)
	if len(addrs) == 0 {
		return errors.New("no listen addresses configured")
	}
	for i, addr := range addrs {
		if err := s.bind(addr); err != nil {
			s.shutdownAll(context.Background())
			s.wg.Wait()
			return err
		}
		// Publish an updated runtime snapshot after each bind so LiveSnapshot
		// readers observe the listener set as it grows and the first generation
		// is live before any admin/preflight request runs (R10-02).
		s.publishBoundRuntimeState(genID, i < len(addrs)-1)
	}
	s.mu.Lock()
	if s.loadedAccessFiles != nil {
		s.loadedAccessFiles.applyLiveMTLSListeners(s.listeners, nil)
	}
	s.mu.Unlock()

	// All startup TCP listeners are bound and the initial generation is live.
	// The hook can inspect QUIC before reconciling restart recovery files.
	s.reportCRLNextUpdates()
	if s.OnInitialGenerationReady != nil {
		s.OnInitialGenerationReady()
	}

	for {
		select {
		case <-ctx.Done():
			s.log.Info("shutdown signal received, draining connections")
			return s.drain()
		case err := <-s.serveErr:
			s.log.Error("listener failed", "error", err)
			s.shutdownAll(context.Background())
			s.wg.Wait()
			return err
		case req, ok := <-reload:
			if !ok {
				s.log.Info("reload input closed, draining connections")
				return s.drain()
			}
			s.doReload(req)
		}
	}
}

// bind starts a cold listener. A local UDP bind failure leaves TCP serving.
func (s *Server) bind(addr string) error {
	entry, err := s.prepareListener(addr, s.cfg, true)
	if err != nil {
		return err
	}
	s.startServing(entry)
	return nil
}

// serverConnContext registers each accepted connection for send timeouts and
// as the HTTP/1 transport interrupt of the request read-deadline owner.
func serverConnContext(ctx context.Context, c net.Conn) context.Context {
	return reqdeadline.ConnContext(respwriter.SendTimeoutContext(ctx, c), c)
}

// buildListenerEntry creates a listenerEntry for addr using cfg for all
// bind-time settings: TLS, mTLS, h2c, HTTP/3, timeouts and header limits.
// The connection cap is listener-owned but live policy, initialized from cfg and
// updated in place at Publish. The entry is NOT yet registered in s.listeners and httpd.Serve
// is NOT yet started — connections queue in the kernel backlog until startServing
// is called. This separation lets doReload stage binds before committing the
// generation, so no 503 responses are served on a new address during an abort.
func (s *Server) buildListenerEntry(addr string, cfg *config.Config) (*listenerEntry, error) {
	return s.prepareListener(addr, cfg, false)
}

func (s *Server) prepareListener(addr string, cfg *config.Config, coldStart bool) (*listenerEntry, error) {
	// cv is a configuration view for this bind: a lightweight Server value whose
	// only purpose is to let the config-reading helper methods (readHeaderTimeout,
	// h2cEnabledForAddr, http3EnabledForAddr, etc.) resolve from cfg rather than
	// s.cfg. Hooks and wg/listeners/serveErr are not needed on cv.
	cv := &Server{cfg: cfg, ACME: s.ACME, MTLSResultHook: s.MTLSResultHook, HTTP3ConnHook: s.HTTP3ConnHook}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen %s: %w", addr, err)
	}

	// Keep one Jul-owned admission wrapper for the listener lifetime. The
	// effective cap is published in place on reload, before TLS, so TLS/HTTP work
	// begins only after admission and no socket rebind is required (#106).
	connLimiter := newDynamicConnLimiter(ln, effectiveConnectionCap(cfg))
	ln = connLimiter

	// The PROXY header is plaintext framing ahead of the ClientHello, so it is
	// stripped before the TLS wrap. The advertised address becomes this
	// listener's peer, which is what client_address then derives from.
	if policy, perr := cv.proxyProtoPolicyForAddr(addr); perr != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("proxy protocol for %s: %w", addr, perr)
	} else if policy != nil {
		ln = &proxyProtoListener{Listener: ln, trusted: policy, log: s.log}
	}

	entry := &listenerEntry{addr: addr, boundAddr: ln.Addr().String(), connLimiter: connLimiter}
	checkAddr, direct := ln.Addr().(*net.TCPAddr)
	_, proxied := ln.(*proxyProtoListener)
	ln = respwriter.WithSendTimeoutListener(ln)

	bindings, minVer, tlsOK := tlsBindingsForAddr(cfg.Servers, addr)
	if tlsOK {
		entry.protocols = &listenerProtocolHistory{}
		if direct && !proxied && checkAddr.AddrPort().Addr().Unmap().IsLoopback() {
			entry.tlsCheckAddr = checkAddr.AddrPort()
		}
		provider, err := cv.certProviderFor(addr, bindings)
		if err != nil {
			_ = ln.Close()
			return nil, fmt.Errorf("tls config for %s: %w", addr, err)
		}
		dyn := &DynamicCertProvider{}
		dyn.Set(provider)
		entry.provider = dyn
		if acmeEnabledForAddr(cfg.Servers, addr) {
			if _, scoped := s.ACME.(listenerScopedACMEManager); scoped {
				entry.certFingerprint = acmeListenerFingerprint(cfg.Servers, addr)
			}
		} else {
			if fp, ok := provider.(*fileCertProvider); ok && fp.fp != "" {
				entry.certFingerprint = fp.fp
			} else {
				entry.certFingerprint = tlsIdentityFingerprint(bindings)
			}
		}
		tlsConf := &tls.Config{
			GetCertificate: dyn.GetCertificate,
			MinVersion:     minVer,
			NextProtos:     cv.listenerNextProtos(addr),
		}

		// The client-certificate policy is read per handshake from a holder a
		// reload swaps at Publish (#486), for both TCP TLS and QUIC.
		ca, err := clientAuthForAddr(cfg.Servers, addr, s.MTLSResultHook)
		if err != nil {
			_ = ln.Close()
			return nil, fmt.Errorf("client auth for %s: %w", addr, err)
		}
		entry.clientAuth = &dynamicClientAuth{}
		entry.clientAuth.set(ca)
		if ca != nil {
			entry.clientAuthFP = ca.fp
		} else {
			entry.clientAuthFP = "off"
		}
		tlsConf.GetConfigForClient = dyn.configForClient(entry.clientAuth.configForClient(tlsConf))
		entry.clientAuthHistory = &clientAuthHistory{}
		recorder := clientAuthRecorder{server: s, address: addr, history: entry.clientAuthHistory}
		ln = clientAuthListener{Listener: tls.NewListener(ln, tlsConf), recorder: recorder}

		// Stage the parallel HTTP/3 (QUIC) listener on the same UDP address when
		// enabled. Its accept loop is not started here, so QUIC connections do
		// not reach the previous handler generation before Publish either. The
		// Alt-Svc state stays AltSvcNone (DynamicAltSvc's zero value) until
		// startServing's Activate call succeeds (#161): Jul never advertises an
		// H3 listener that has not actually started.
		if cv.http3EnabledForAddr(addr) {
			entry.h3Configured = true
			entry.altSvc = &DynamicAltSvc{}
			h3, err := newStagedHTTP3WithLimits(addr, tlsConf,
				altSvcMiddleware(s.listenerHandler(addr, entry.protocols), entry.altSvc), s.HTTP3ConnHook, s.log, h3Limits{
					maxHeaderBytes: cv.maxHeaderBytes(addr),
					idleTimeout:    cv.idleTimeout(addr),
					connLimit:      effectiveConnectionCap(cfg),
					clientAuth:     recorder,
				})
			switch {
			case err == nil:
				entry.h3 = h3
				entry.altSvcMaxAge = cv.http3MaxAgeForAddr(addr)
				h3.SetOnExit(func(exitErr error) {
					s.failHTTP3(entry.altSvc, HTTP3AcceptLoopFailed)
					s.log.Warn("http3 accept loop ended unexpectedly; clearing Alt-Svc advertisement", "addr", addr, "error", exitErr)
				})
			case coldStart && errors.Is(err, errHTTP3UDPBind):
				reason := HTTP3BindFailed
				if errors.Is(err, syscall.EADDRINUSE) {
					reason = HTTP3AddressInUse
				}
				s.failHTTP3(entry.altSvc, reason)
				s.log.Error("http3 UDP bind failed; serving TCP only", "addr", addr, "error", err)
			default:
				_ = ln.Close()
				return nil, fmt.Errorf("http3 %s: %w", addr, err)
			}
		} else if http3Compiled {
			// HTTP/3 is not enabled for this address in the current process, but
			// this binary can serve it. A client may still be holding an Alt-Svc
			// advertisement cached from before a restart that disabled it (or
			// from a different process generation); Jul has no persisted prior
			// state to consult, so it always emits an explicit clear rather than
			// silently omitting the header (#161 cold-restart-disabled decision).
			entry.altSvc = &DynamicAltSvc{}
			s.setAltSvc(entry.altSvc, AltSvcClear, "")
		}
	}

	httpd := &http.Server{
		Addr:              addr,
		Handler:           altSvcMiddleware(s.listenerHandler(addr, entry.protocols), entry.altSvc),
		ReadHeaderTimeout: cv.readHeaderTimeout(addr),
		ReadTimeout:       cv.readTimeout(addr),
		WriteTimeout:      cv.writeTimeout(addr),
		IdleTimeout:       cv.idleTimeout(addr),
		MaxHeaderBytes:    cv.maxHeaderBytes(addr),
		ErrorLog:          logthrottle.ServerErrorLog(),
		ConnContext:       serverConnContext,
	}
	// On a plaintext listener, optionally accept cleartext HTTP/2 (h2c) so
	// native gRPC clients can connect without TLS. TLS listeners already
	// negotiate HTTP/2 via ALPN, so this only applies when !tlsOK.
	if !tlsOK && cv.h2cEnabledForAddr(addr) {
		enableH2C(httpd)
	}
	httpd.ConnState = func(connection net.Conn, state http.ConnState) {
		respwriter.SendTimeoutConnState(connection, state)
		if s.ConnStateHook != nil {
			s.ConnStateHook(connection, state)
		}
	}
	entry.httpd = httpd
	entry.ln = ln
	// Capture the bind fingerprint at entry-creation time so that future
	// listenerBoundRebindRequired calls can detect in-place CA/CRL rotation
	// (same path, changed file contents) without re-reading the current file.
	entry.boundFingerprint = listenerBindFingerprint(cfg, addr)
	return entry, nil
}

// startServing registers entry in s.listeners and starts httpd.Serve in a
// goroutine. Call only after the handler generation that covers entry.addr has
// been committed so in-flight connections see the correct handlers immediately.
func (s *Server) startServing(entry *listenerEntry) {
	s.mu.Lock()
	s.listeners[entry.addr] = entry
	s.mu.Unlock()

	s.log.Info("listening", "addr", entry.addr, "tls", entry.provider != nil, "http3", entry.h3 != nil)

	if entry.h3 != nil {
		if err := entry.h3.Activate(); err != nil {
			s.log.Error("http3 activation failed", "addr", entry.addr, "error", err)
			s.failHTTP3(entry.altSvc, HTTP3ActivationFailed)
		} else {
			// #161: only a successfully activated H3 listener is advertised.
			s.advertiseHTTP3(entry.altSvc, altSvcHeaderValue(entry.addr, entry.altSvcMaxAge))
		}
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		if err := entry.httpd.Serve(entry.ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			select {
			case s.serveErr <- fmt.Errorf("serve %s: %w", entry.addr, err):
			default:
			}
		}
	}()
}

// boundListenerSnapshot returns a copy of the currently bound listener metadata
// map. It must be called with the caller holding any lock needed for s.listeners
// consistency; LiveSnapshot callers should use the atomic runtimeState instead.
func (s *Server) boundListenerSnapshot() map[string]BoundListenerInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return copyListenerMapFromEntries(s.listeners)
}

// listenerBoundRebindRequired reports whether any listener that is kept across
// the reload has bind-time properties that differ between the bound state and
// the candidate config. Unlike ListenerRebindRequired (which compares two config
// objects and may miss in-place file rotation because both sides read the same
// current file), this method uses the fingerprint captured at bind time for the
// old side, so a CA or CRL file rotated in place without changing its configured
// path is correctly detected.
func (s *Server) listenerBoundRebindRequired(next *config.Config) (string, bool) {
	for _, addr := range uniqueListenAddrs(next.Servers) {
		s.mu.Lock()
		entry := s.listeners[addr]
		s.mu.Unlock()
		if entry == nil {
			continue // newly added address: will be bound fresh
		}
		if entry.boundFingerprint != listenerBindFingerprint(next, addr) {
			return fmt.Sprintf(
				"listener %s has bind-time settings (timeouts, header limits, h2c, HTTP/3, TLS, or mutual TLS) that changed; these are fixed when the listener binds and take effect on restart",
				addr,
			), true
		}
	}
	return "", false
}

// acquireGen registers an in-flight request against the current generation and
// returns it. If the generation it loaded is already being retired (its
// resources may be closing), it releases the registration and retries against
// the generation now installed, which is never the retiring one because the
// replacement is stored before a generation is marked retiring. It returns nil
// only when no generation is installed yet.
//
// Correctness of the swap relies on Go's sequentially consistent atomics: a
// request increments inflight before reading retiring, while retireGen stores
// retiring before reading inflight. So if retireGen observes inflight == 0 and
// closes resources, any request whose increment it missed is guaranteed to
// observe retiring == true here and retry on the live generation instead of
// touching the closed resources.
// Reservations discarded on retry are appended to discarded rather than
// released: releasing may close a retired sink, and acquireGen can run under
// the download-budget selection lock.
func (s *Server) acquireGen(discarded *[]*genAccessHolds) (*handlerGen, *genAccessHolds) {
	for {
		g := s.handlers.Load()
		if g == nil {
			return nil, nil
		}
		g.inflight.Add(1)
		// Reserve access sinks before the retiring check: retirement closes
		// them only after setting retiring, so a reservation that passes the
		// check is held before any forced close can begin.
		holds := g.reserveAccess()
		if g.retiring.Load() {
			if holds != nil {
				*discarded = append(*discarded, holds)
			}
			g.release()
			continue
		}
		return g, holds
	}
}

// genAccessHolds is one request's reservation of its generation's access sinks.
type genAccessHolds []*middleware.AccessHolds

func (g *handlerGen) reserveAccess() *genAccessHolds {
	if len(g.accessSets) == 0 {
		return nil
	}
	holds := make(genAccessHolds, 0, len(g.accessSets))
	for _, set := range g.accessSets {
		holds = append(holds, set.Reserve())
	}
	return &holds
}

func (h *genAccessHolds) attach(ctx context.Context) context.Context {
	if h == nil {
		return ctx
	}
	return middleware.WithAccessHolds(ctx, (*h)...)
}

func (h *genAccessHolds) release() {
	if h == nil {
		return
	}
	for _, holds := range *h {
		holds.Release()
	}
}

// retireGen closes the resources of a swapped-out generation after its in-flight
// requests drain, or after the shutdown grace period if they do not.
// retireResources is the factory-supplied closer for that generation and may be
// nil (the initial generation owns nothing a previous one did not).
// retireRedaction removes the generation's secrets from the active redaction
// set. If the generation drains within the grace timeout it is removed from
// the active generation set. If the grace timeout fires first, the generation's
// secrets are moved to retiredRedaction instead, so secret masking outlives
// forced resource closure without blocking process shutdown (R8-14, R9-03).
func (s *Server) retireGen(g *handlerGen, retireResources, retireRedaction, retireToTombstone func()) {
	if g == nil || retireResources == nil {
		return
	}
	g.retire = retireResources
	g.retiring.Store(true)
	// From here the generation accepts no new background work: admitBackground
	// observes the retiring flag and refuses. Operations already leased keep the
	// generation open exactly like an in-flight request.
	if g.inflight.Load() == 0 {
		s.retireTransport(g, "graceful")
		if retireRedaction != nil {
			retireRedaction()
		}
		return
	}
	if retireToTombstone == nil {
		retireToTombstone = retireRedaction
	}
	grace := s.shutdownTimeout()

	// Close resources when the generation drains or the grace timeout fires,
	// whichever comes first.
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		t := time.NewTimer(grace)
		defer t.Stop()
		mode := "graceful"
		select {
		case <-g.drained:
		case <-t.C:
			mode = "forced"
			s.log.Warn("reload: previous handler generation did not drain within grace; closing its resources",
				"grace", grace, "generation", g.genID, "background_operations", g.bg.Active())
		}
		s.retireTransport(g, mode)
	}()

	// Wait for genuine drain, but do not block shutdown. If the drain completes
	// within grace, retire the redaction normally. If it does not, move the
	// generation's secrets to retiredRedaction so masking continues until the
	// process exits while the shutdown wait group remains bounded (R9-03).
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		t := time.NewTimer(grace)
		defer t.Stop()
		select {
		case <-g.drained:
			if retireRedaction != nil {
				retireRedaction()
			}
		case <-t.C:
			s.moveRedactionToRetired(retireToTombstone)
		}
	}()
}

func (s *Server) retireTransport(g *handlerGen, mode string) {
	if g.doRetire() && s.TransportRetiredHook != nil {
		s.TransportRetiredHook(mode)
	}
}

// moveRedactionToRetired transfers a generation's redaction state into the
// permanent retired union. It is used when a generation fails to drain before
// the resource grace timeout, so secrets stay masked without an unbounded
// shutdown waiter.
func (s *Server) moveRedactionToRetired(retireRedaction func()) {
	if retireRedaction == nil {
		return
	}
	// The callback (e.g. retireRedactionForGen) acquires redactMu itself, so
	// do not hold it across the call: that would deadlock.
	retireRedaction()
	s.redactMu.Lock()
	defer s.redactMu.Unlock()
	// Recompute the live union after retiring the generation; any secrets that
	// were unique to it are now captured in retiredRedaction.
	redact.Install(s.redactUnionLocked())
}

// retireRedactionForGen extracts the generation's redaction state and adds it
// to retiredRedaction. It is used as the retireRedaction callback when a
// generation's resource grace timeout fires before the generation drains.
func (s *Server) retireRedactionForGen(genID uint64) {
	s.redactMu.Lock()
	defer s.redactMu.Unlock()
	state, ok := s.redactGens[genID]
	if !ok {
		return
	}
	delete(s.redactGens, genID)
	delete(s.redactGenBases, genID)
	if s.retiredRedaction.Count() == 0 {
		s.retiredRedaction = state
	} else {
		s.retiredRedaction = s.retiredRedaction.Union(state)
	}
	redact.Install(s.redactUnionLocked())
}

// uploadCandidate reports whether a request may carry a body eligible for
// upload pacing. Only these requests select the upload budget, so its
// transition fence never blocks GETs or requests known to be empty.
func uploadCandidate(r *http.Request) bool {
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
	default:
		return false
	}
	return r.Body != nil && r.Body != http.NoBody && r.ContentLength != 0
}

// dynamicHandler returns a handler that dispatches to the currently-installed
// handler for addr, so reload can swap behavior atomically while keeping the
// previous generation's resources alive until its in-flight requests drain.
// It also installs the generation-scoped upstream pool snapshots into the
// request context so every request observes the backend set that was live when
// its generation began (R7-03).
func (s *Server) dynamicHandler(addr string) http.Handler {
	return s.listenerHandler(addr, nil)
}

func (s *Server) listenerHandler(addr string, protocols *listenerProtocolHistory) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trackUpload := s.UploadBudget != nil && uploadCandidate(r)
		trackDownloadScope := s.DownloadBudget != nil && s.DownloadSubpools != nil
		var pacingScope *pacingRequestScope
		if trackDownloadScope || trackUpload {
			r = middleware.NormalizeRequestID(r)
			pacingScope = newPacingRequestScope(addr, r)
		}
		var (
			g          *handlerGen
			holds      *genAccessHolds
			discarded  []*genAccessHolds
			grpcSource streamevidence.Source
		)
		var before *runtimeState
		if protocols != nil {
			before = s.runtimeState.Load()
		}
		pin := func() {
			g, holds = s.acquireGen(&discarded)
			if s.NativeGRPC == nil || g == nil || r.ProtoMajor != 2 || r.Method != http.MethodPost {
				return
			}
			ct := r.Header.Get("Content-Type")
			if ct == "application/grpc" || strings.HasPrefix(ct, "application/grpc+") || strings.HasPrefix(ct, "application/grpc;") {
				grpcSource = streamevidence.Source{
					Store: s.NativeGRPC, Listen: addr, Generation: g.genID, Activation: g.activation.Load(),
					PoolGeneration: &s.grpcPoolGeneration,
				}
			}
		}
		if trackUpload && trackDownloadScope {
			upload, download := downloadbudget.SelectScopedPair(s.UploadBudget, s.DownloadBudget, pacingScope, pin)
			ctx := downloadbudget.WithSelection(r.Context(), download)
			r = r.WithContext(downloadbudget.WithUploadSelection(ctx, upload))
		} else {
			if s.DownloadBudget != nil {
				pinGen := pin
				pin = func() {
					var budget *downloadbudget.Budget
					var lease *downloadbudget.UnpacedLease
					var err error
					if trackDownloadScope {
						budget, lease, err = s.DownloadBudget.SelectScopedWith(pinGen, pacingScope)
					} else {
						budget, lease, err = s.DownloadBudget.SelectTrackedWith(pinGen)
					}
					r = r.WithContext(downloadbudget.WithSelection(r.Context(), downloadbudget.Selection{Budget: budget, Lease: lease, Err: err}))
				}
			}
			if trackUpload {
				budget, lease, err := s.UploadBudget.SelectScopedWith(pin, pacingScope)
				r = r.WithContext(downloadbudget.WithUploadSelection(r.Context(), downloadbudget.Selection{Budget: budget, Lease: lease, Err: err}))
			} else {
				pin()
			}
		}
		if selection, ok := downloadbudget.UploadSelectionFromContext(r.Context()); ok && selection.Lease != nil {
			defer selection.Lease.DoneUnlessBodyOwned()
		}
		if selection, ok := downloadbudget.SelectionFromContext(r.Context()); ok && selection.Lease != nil {
			defer selection.Lease.Done()
		}
		for _, d := range discarded {
			d.release()
		}
		if g == nil {
			http.Error(w, "503 Service Unavailable", http.StatusServiceUnavailable)
			return
		}
		// net/http flushes buffered HTTP/1 output after ServeHTTP returns, and
		// the access record waits for that flush. Hold the generation, and
		// with it the access-log sinks, until the record has been emitted.
		finish := func() {
			holds.release()
			g.release()
		}
		defer func() {
			if !respwriter.AfterHTTP1Finalization(r, finish) {
				finish()
			}
		}()
		h, ok := g.handlers[addr]
		if !ok || h == nil {
			http.Error(w, "503 Service Unavailable", http.StatusServiceUnavailable)
			return
		}
		var activation uint64
		if before != nil && before.Generation == g.genID && !s.publishing.Load() &&
			s.runtimeState.Load() == before {
			// A generation containing the address also covers staged listeners
			// that have just started accepting before the snapshot refresh.
			activation = before.ActivationID
		}
		ctx := holds.attach(r.Context())
		ctx = downloadbudget.WithGenerationPoolBindings(ctx, g.pacingPools)
		if len(g.snapshots) > 0 {
			ctx = upstream.WithSnapshot(ctx, g.snapshots)
		}
		// Install the generation's background lease so a handler that must keep
		// working after ServeHTTP returns (cache stale revalidation) can hold
		// this generation open instead of escaping its accounting.
		ctx = background.WithLease(ctx, g)
		ctx = respwriter.WithExchangeRegistry(ctx, s.exchanges, g.genID, addr)
		if grpcSource.Store != nil {
			ctx = streamevidence.WithSource(ctx, grpcSource)
		}
		// One read-deadline owner per request or stream, on the transport's
		// own writer (ADR 0032 H6). End runs before the handler returns, so
		// no inspection timer or abort touches w afterwards.
		deadlines := reqdeadline.NewForRequest(w, r)
		defer deadlines.End()
		ctx = reqdeadline.With(ctx, deadlines)

		s.mu.Lock()
		entry := s.listeners[addr]
		s.mu.Unlock()
		var caHolder *dynamicClientAuth
		if entry != nil {
			caHolder = entry.clientAuth
		}
		certChecked := false
		var verifyCert func(*tls.ConnectionState, bool, bool) (bool, error)
		if caHolder != nil {
			verifyCert = func(cs *tls.ConnectionState, locRequire, bare bool) (bool, error) {
				before := s.runtimeState.Load()
				bundle := caHolder.current.Load()
				if bare && (bundle == nil || bundle.mode != tls.RequireAndVerifyClientCert) {
					return false, nil
				}
				verified, err := bundle.verifyRequest(cs, locRequire)
				if err != nil && cs != nil && before != nil && before.Generation == g.genID &&
					before.Listeners[addr].clientAuth == bundle {
					outcome := "client_certificate_required"
					if len(cs.PeerCertificates) != 0 {
						outcome = clientAuthRejectionOutcome(err)
					}
					transport := "tcp"
					if r.ProtoMajor == 3 {
						transport = "quic"
					}
					recorder := clientAuthRecorder{server: s, address: addr, history: entry.clientAuthHistory}
					recorder.record(before.ActivationID, "http_enforcement", transport, clientAuthName(cs.ServerName), cs.NegotiatedProtocol, outcome)
				}
				return verified, err
			}
			ctx = respwriter.WithClientCertVerifier(ctx, func(cs *tls.ConnectionState, locRequire bool) (bool, error) {
				certChecked = true
				return verifyCert(cs, locRequire, false)
			})
		}

		reqWithCtx := r.WithContext(ctx)
		if caHolder != nil {
			w = wrapBareClientAuthCheck(w, func() error {
				_, err := verifyCert(r.TLS, false, true)
				return err
			}, &certChecked)
		}
		h.ServeHTTP(w, reqWithCtx)

		if ex := respwriter.ActiveExchangeFrom(ctx); ex != nil && ex.ShouldAbortStream() {
			panic(http.ErrAbortHandler)
		}
		if activation != 0 && (r.ProtoMajor != 1 || r.ProtoMinor == 1) && r.Context().Err() == nil {
			var connection uint64
			if r.ProtoMajor == 3 {
				connection = h3ConnectionActivation(r.Context())
			}
			protocols.observe(r.ProtoMajor, activation, connection, time.Now())
		}
	})
}

type bareClientAuthWriter struct {
	http.ResponseWriter
	verify   func() error
	checked  *bool
	decided  bool
	rejected bool
}

func wrapBareClientAuthCheck(w http.ResponseWriter, verify func() error, checked *bool) http.ResponseWriter {
	bw := &bareClientAuthWriter{
		ResponseWriter: w,
		verify:         verify,
		checked:        checked,
	}
	return respwriter.Wrap(bw, w)
}

func (w *bareClientAuthWriter) checkOnce() bool {
	if w.decided {
		return w.rejected
	}
	w.decided = true
	if w.checked != nil && *w.checked {
		return false
	}
	if err := w.verify(); err != nil {
		w.rejected = true
		http.Error(w.ResponseWriter, "client certificate required", http.StatusForbidden)
		return true
	}
	return false
}

func (w *bareClientAuthWriter) WriteHeader(code int) {
	if w.checkOnce() {
		return
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *bareClientAuthWriter) Write(p []byte) (int, error) {
	if w.checkOnce() {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

// registerRedactionGen adds genID's secrets to the active set and atomically
// installs the union of all active generations' redaction states. Mutation,
// union computation, and global installation happen under redactMu so a stale
// asynchronous retirement can never overwrite a newer generation's union.
func (s *Server) registerRedactionGen(genID uint64, state redact.State) {
	s.redactMu.Lock()
	defer s.redactMu.Unlock()
	if s.redactGens == nil {
		s.redactGens = make(map[uint64]redact.State)
	}
	if s.redactGenBases == nil {
		s.redactGenBases = make(map[uint64]redact.State)
	}
	s.redactGens[genID] = state
	s.redactGenBases[genID] = state
	redact.Install(s.redactUnionLocked())
}

// mergeRedactionGen updates the bounded candidate-metadata overlay of an
// existing handler generation without changing its identity. A semantic no-op
// keeps the same handlers and resources, so their prior secrets must remain
// masked even when the accepted raw representation no longer marks an equal
// effective value as a secret reference.
func (s *Server) mergeRedactionGen(genID uint64, candidate redact.State, effective *config.Config) {
	s.redactMu.Lock()
	defer s.redactMu.Unlock()
	base, ok := s.redactGenBases[genID]
	if !ok {
		base = s.redactGens[genID]
		if s.redactGenBases == nil {
			s.redactGenBases = make(map[uint64]redact.State)
		}
		s.redactGenBases[genID] = base
	}
	// Preserve a previous reference's value when the accepted raw form becomes
	// a literal with the same effective bytes. Drop metadata-only values once
	// they no longer occur in the current effective config, keeping repeated
	// ignored-only no-ops bounded to current state rather than event history.
	retained := s.redactGens[genID].Retain(func(value string) bool {
		return config.ContainsStringValue(effective, value)
	})
	s.redactGens[genID] = base.Union(retained).Union(candidate)
	redact.Install(s.redactUnionLocked())
}

// retireRedactionGen removes genID's secrets and atomically installs the union
// of the remaining active generations. It is called once a generation has
// actually drained, not when its resource teardown timeout fires, so secret
// masking outlives forced resource closure.
func (s *Server) retireRedactionGen(genID uint64) {
	s.redactMu.Lock()
	defer s.redactMu.Unlock()
	delete(s.redactGens, genID)
	delete(s.redactGenBases, genID)
	redact.Install(s.redactUnionLocked())
}

// redactUnionLocked returns the union of all registered generation redaction
// states. Callers must hold s.redactMu.
func sha256Digest(data []byte) [32]byte {
	return sha256.Sum256(data)
}

func (s *Server) redactUnionLocked() redact.State {
	var merged redact.State
	first := true
	for _, state := range s.redactGens {
		if first {
			merged = state
			first = false
		} else {
			merged = merged.Union(state)
		}
	}
	if !first && s.retiredRedaction.Count() > 0 {
		merged = merged.Union(s.retiredRedaction)
	} else if first && s.retiredRedaction.Count() > 0 {
		merged = s.retiredRedaction
	} else if first {
		merged = redact.EmptyState()
	}
	return merged
}

func recordPublicationIdentity(result *ReloadResult, before, after LiveSnapshot) {
	if after.Generation == 0 || after.ActivationID == 0 || before.ActivationID == after.ActivationID {
		return
	}
	result.PublicationActivation = after.ActivationID
}

func reloadContextTimedOut(ctx context.Context) bool {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return true
	}
	// Timer delivery can lag on a contended runner, so compare the wall-clock
	// deadline as well as the context error.
	deadline, ok := ctx.Deadline()
	return ok && !time.Now().Before(deadline)
}

// doReload loads, validates, and applies a new configuration. On any failure it
// logs and keeps the running configuration so a bad edit never causes downtime.
//
// The reload is now driven by a single ReloadPlan value (ADR 0011). Phases:
//  1. Resolve   — expand secrets, compute effective config + redaction + fingerprint.
//  2. Validate  — structural/runtime validation on the raw source config.
//  3. Lifecycle — compare candidate effective fingerprint to startup fingerprint.
//  4. ChangeAssessment — prove whether serving inputs are unchanged.
//  5. Prepare   — build handlers, stage upstream pools and closers.
//  6. StageListeners — bind new TCP listeners (and HTTP/3) without serving.
//  7. Publish   — commit generation, install redaction, swap configs + handlers.
//  8. Activate  — start serving on staged listeners.
//  9. Retire    — remove listeners no longer in the config.
//
// 10. PostCommit — log level, GOMAXPROCS, stream reload.
// On any failure before Publish, plan.Abort() releases candidate resources.
func (s *Server) doReload(req ReloadRequest) {
	preparedOwned := req.PreparedAdmin != nil
	result := ReloadResult{
		ID:        req.ID,
		Source:    req.Source,
		StartedAt: time.Now(),
		HTTP:      ReloadSubsystemResult{Status: ReloadSubsystemNotRun},
		Stream:    ReloadSubsystemResult{Status: ReloadSubsystemNotRun},
		Admin:     ReloadSubsystemResult{Status: ReloadSubsystemNotRun},
	}
	if s.OnReloadStart != nil {
		s.OnReloadStart()
	}
	// Send the result only after any prepared resources have been released.
	// The abort defer is registered second so it runs first (LIFO), ensuring
	// callers observe the abort callback before the result is delivered.
	defer func() {
		if req.Candidate != nil && config.CountSecretRefs(req.Candidate.Raw) > 0 {
			sanitizeManagedReloadErrors(&result)
		}
		s.sendReloadResult(req.Result, &result)
		if req.Finalized != nil {
			<-req.Finalized
		}
	}()
	defer func() {
		if preparedOwned {
			req.PreparedAdmin.Abort()
		}
	}()

	if s.source == nil {
		result.Outcome = ReloadNotApplied
		result.Error = "reload source is nil"
		return
	}
	// All reloads operate on the persisted configuration: admin apply writes
	// the candidate before submitting, and SIGHUP/file-watch load from source.
	result.Persisted = true

	// Derive a per-request context bounded by the caller's deadline. A zero
	// deadline means no per-request bound; the process context still governs
	// cancellation. The deadline is based on the currently serving config's
	// reload_timeout, so a candidate that changes reload_timeout affects the
	// next transaction, never this one (R15-01).
	reloadCtx := s.baseCtx
	if !req.Deadline.IsZero() {
		ctx, cancel := context.WithDeadline(s.baseCtx, req.Deadline)
		defer cancel()
		reloadCtx = ctx
	}

	reloadCtx = config.WithCacheCutoverMode(reloadCtx, req.CacheCutover)

	s.log.Info("reloading configuration", "source", s.source.Name(), "reload_id", req.ID)

	var plan *ReloadPlan
	if req.Candidate != nil {
		if req.AuthGeneration != "" && req.ValidateAuthGeneration != nil && !req.ValidateAuthGeneration(req.AuthGeneration) {
			result.Outcome = ReloadNotApplied
			result.FailedPhase = "auth_cas"
			result.DesiredVersion = s.versions.Config(req.Candidate.Effective)
			result.ServingVersion = s.LiveSnapshot().EffectiveVersion
			result.Error = "admin authentication changed since the managed candidate was authorized"
			return
		}
		if req.ExpectedGeneration != 0 && s.LiveSnapshot().Generation != req.ExpectedGeneration {
			result.Outcome = ReloadNotApplied
			result.FailedPhase = "runtime_cas"
			result.DesiredVersion = s.versions.Config(req.Candidate.Effective)
			result.ServingVersion = s.LiveSnapshot().EffectiveVersion
			result.Error = "live runtime changed since the managed candidate was authorized"
			return
		}
		// Admin apply path: use the exact candidate that passed preflight.
		// If the on-disk file has diverged from the candidate's raw digest, reject
		// this correlated transaction. Loading and publishing a different source
		// config under the same request ID would make its result untruthful.
		if s.candidateStillValid(req) {
			plan = s.newReloadPlan(reloadCtx, req.Candidate.Raw, req.Candidate, req.PreparedAdmin)
			plan.keepOpenEntries = req.KeepOpenEntries
			plan.tlsNameReviewRoute = req.TLSNameReviewRoute
			plan.grpcMappingReview = req.GRPCMappingReview
			plan.pluginRevisionReview = req.PluginRevisionReview
			preparedOwned = false
		} else {
			result.Outcome = ReloadNotApplied
			result.FailedPhase = "persisted_cas"
			result.DesiredVersion = s.versions.Config(req.Candidate.Effective)
			result.ServingVersion = s.LiveSnapshot().EffectiveVersion
			result.Error = "persisted configuration no longer matches the managed candidate"
			s.log.Warn("reload: managed candidate no longer matches persisted file; rejecting correlated transaction", "source", s.source.Name(), "reload_id", req.ID)
			return
		}
	}
	if plan == nil {
		newCfg, err := s.source.Load()
		if err != nil {
			s.log.Error("reload aborted: load failed", "error", err, "reload_id", req.ID)
			result.Outcome = ReloadNotApplied
			result.FailedPhase = "load"
			result.Error = "load: " + err.Error()
			return
		}
		plan = s.newReloadPlan(reloadCtx, newCfg, nil, nil)
		plan.keepOpenEntries = req.KeepOpenEntries
	}
	result.StartedAt = plan.start

	// Phase 1–4: resolve and validate the candidate, enforce lifecycle, then
	// assess whether serving semantics are proven unchanged. Assessment happens
	// before HandlerFactory so a no-op consumes no generation ID or resources.
	for _, phase := range []struct {
		name string
		fn   func() error
	}{
		{"resolve", plan.Resolve},
		{"validate", plan.Validate},
		{"lifecycle", plan.Lifecycle},
		{"change_assessment", plan.AssessServingChange},
	} {
		if err := phase.fn(); err != nil {
			plan.Abort()
			result.CompletedAt = time.Now()
			result.DurationMS = time.Since(plan.start).Milliseconds()
			result.Outcome = ReloadNotApplied
			result.FailedPhase = phase.name
			result.recordPluginFailure(plan.Candidate, err)
			if reloadContextTimedOut(reloadCtx) {
				result.TimedOut = true
				result.TimedOutPhase = phase.name
			}
			result.Error = phase.name + ": " + err.Error() + "; reload aborted"
			s.log.Error("reload aborted", "stage", phase.name, "error", err, "reload_id", req.ID)
			return
		}
	}
	result.DesiredVersion = plan.EffectiveVersion
	// Recheck every managed CAS before either terminal no-change adoption or
	// expensive preparation. A no-op cannot bless a stale persisted candidate,
	// stale runtime authorization, or stale admin-auth generation.
	if req.Candidate != nil && !s.candidateStillValid(req) {
		plan.Abort()
		result.CompletedAt = time.Now()
		result.DurationMS = time.Since(plan.start).Milliseconds()
		result.Outcome = ReloadNotApplied
		result.FailedPhase = "persisted_cas"
		result.ServingVersion = s.LiveSnapshot().EffectiveVersion
		result.Error = "persisted configuration changed while the managed candidate was preparing"
		s.log.Warn("reload: managed candidate changed during preparation; aborting before publish", "source", s.source.Name(), "reload_id", req.ID)
		return
	}
	runtimeChanged := func() bool {
		if req.Candidate == nil {
			return false
		}
		live := s.LiveSnapshot()
		return (req.ExpectedGeneration != 0 && live.Generation != req.ExpectedGeneration) ||
			(req.ExpectedServingVersion != "" && live.EffectiveVersion != req.ExpectedServingVersion)
	}
	if runtimeChanged() {
		plan.Abort()
		result.CompletedAt = time.Now()
		result.DurationMS = time.Since(plan.start).Milliseconds()
		result.Outcome = ReloadNotApplied
		result.FailedPhase = "runtime_cas"
		result.ServingVersion = s.LiveSnapshot().EffectiveVersion
		result.Error = "live runtime changed while the managed candidate was preparing"
		return
	}
	if req.Candidate != nil && req.AuthGeneration != "" && req.ValidateAuthGeneration != nil && !req.ValidateAuthGeneration(req.AuthGeneration) {
		plan.Abort()
		result.CompletedAt = time.Now()
		result.DurationMS = time.Since(plan.start).Milliseconds()
		result.Outcome = ReloadNotApplied
		result.FailedPhase = "auth_cas"
		result.ServingVersion = s.LiveSnapshot().EffectiveVersion
		result.Error = "admin authentication changed while the managed candidate was preparing"
		return
	}

	if plan.inspectionLimitsOnly {
		before := s.LiveSnapshot()
		if err := plan.PublishInspectionLimitsOnly(); err != nil {
			plan.Abort()
			result.CompletedAt = time.Now()
			result.DurationMS = time.Since(plan.start).Milliseconds()
			result.Outcome = ReloadNotApplied
			result.FailedPhase = "publish"
			if reloadContextTimedOut(reloadCtx) {
				result.TimedOut = true
				result.TimedOutPhase = "publish"
			}
			result.Error = "publish: " + err.Error() + "; reload aborted"
			s.log.Error("inspection limits publication aborted", "error", err, "reload_id", req.ID)
			return
		}
		result.CompletedAt = time.Now()
		result.DurationMS = time.Since(plan.start).Milliseconds()
		result.Outcome = ReloadAppliedLive
		result.Published = true
		recordPublicationIdentity(&result, before, s.LiveSnapshot())
		result.ServingVersion = s.LiveSnapshot().EffectiveVersion
		result.HTTP = ReloadSubsystemResult{Status: ReloadSubsystemSkipped}
		result.Stream = ReloadSubsystemResult{Status: ReloadSubsystemSkipped}
		result.Admin = ReloadSubsystemResult{Status: ReloadSubsystemSkipped}
		result.PhaseDurations = make(map[string]int64, len(plan.phaseDurations))
		for k, v := range plan.phaseDurations {
			result.PhaseDurations[k] = v.Milliseconds()
		}
		s.log.Info("inspection limits published without rebuilding handlers",
			"duration_ms", result.DurationMS, "generation", plan.inspectionGeneration, "reload_id", req.ID)
		return
	}

	if plan.ServingChange.NoChange {
		plan.AdoptMetadata()
		plan.Abort()
		result.CompletedAt = time.Now()
		result.DurationMS = time.Since(plan.start).Milliseconds()
		result.Outcome = ReloadNoChange
		result.ServingVersion = s.LiveSnapshot().EffectiveVersion
		result.HTTP = ReloadSubsystemResult{Status: ReloadSubsystemSkipped}
		result.Stream = ReloadSubsystemResult{Status: ReloadSubsystemSkipped}
		result.Admin = ReloadSubsystemResult{Status: ReloadSubsystemSkipped}
		if len(plan.phaseDurations) > 0 {
			result.PhaseDurations = make(map[string]int64, len(plan.phaseDurations))
			for k, v := range plan.phaseDurations {
				result.PhaseDurations[k] = v.Milliseconds()
			}
		}
		s.log.Info("configuration reload skipped: serving state unchanged",
			"source", req.Source.String(), "duration_ms", result.DurationMS, "reload_id", req.ID)
		return
	}

	// Phase 5–6: build generation-owned resources and stage new listeners.
	for _, phase := range []struct {
		name string
		fn   func() error
	}{
		{"prepare", plan.Prepare},
		{"stage_listeners", plan.StageListeners},
	} {
		if err := phase.fn(); err != nil {
			plan.Abort()
			result.CompletedAt = time.Now()
			result.DurationMS = time.Since(plan.start).Milliseconds()
			result.Outcome = ReloadNotApplied
			result.FailedPhase = phase.name
			result.recordPluginFailure(plan.Candidate, err)
			if reloadContextTimedOut(reloadCtx) {
				result.TimedOut = true
				result.TimedOutPhase = phase.name
			}
			result.Error = phase.name + ": " + err.Error() + "; reload aborted"
			s.log.Error("reload aborted", "stage", phase.name, "error", err, "reload_id", req.ID)
			return
		}
	}

	managedConflict := func() (string, string) {
		if req.Candidate != nil && !s.candidateStillValid(req) {
			return "persisted_cas", "persisted configuration changed while the managed candidate was preparing"
		}
		if runtimeChanged() {
			return "runtime_cas", "live runtime changed while the managed candidate was preparing"
		}
		if req.Candidate != nil && req.AuthGeneration != "" && req.ValidateAuthGeneration != nil && !req.ValidateAuthGeneration(req.AuthGeneration) {
			return "auth_cas", "admin authentication changed while the managed candidate was preparing"
		}
		return "", ""
	}
	rejectManagedConflict := func() bool {
		phase, message := managedConflict()
		if phase == "" {
			return false
		}
		plan.Abort()
		result.CompletedAt = time.Now()
		result.DurationMS = time.Since(plan.start).Milliseconds()
		result.Outcome = ReloadNotApplied
		result.FailedPhase = phase
		result.ServingVersion = s.LiveSnapshot().EffectiveVersion
		result.Error = message
		if phase == "persisted_cas" {
			s.log.Warn("reload: managed candidate changed during preparation; aborting before publish", "source", s.source.Name(), "reload_id", req.ID)
		}
		return true
	}
	if rejectManagedConflict() {
		return
	}

	// Scope changes drain unpaced work before the final managed checks and hold
	// the selection fence until publication or abort. Tuning keeps admission open.
	if err := plan.PreparePacingPublication(); err != nil {
		plan.Abort()
		result.CompletedAt = time.Now()
		result.DurationMS = time.Since(plan.start).Milliseconds()
		result.Outcome = ReloadNotApplied
		result.FailedPhase = "publish"
		if reloadContextTimedOut(reloadCtx) {
			result.TimedOut = true
			result.TimedOutPhase = "publish"
		}
		result.Error = "publish: " + err.Error()
		s.log.Error("reload aborted", "stage", "publish", "error", err, "reload_id", req.ID)
		return
	}

	// Preparation may be expensive. Repeat the exact CAS checks at the Publish
	// boundary so work performed after assessment cannot publish stale state.
	if rejectManagedConflict() {
		return
	}

	// Phase 7: publish — this is the point of no return.
	beforePublication := s.LiveSnapshot()
	if _, err := plan.Publish(); err != nil {
		plan.Abort()
		result.CompletedAt = time.Now()
		result.DurationMS = time.Since(plan.start).Milliseconds()
		result.Outcome = ReloadNotApplied
		result.FailedPhase = "publish"
		if reloadContextTimedOut(reloadCtx) {
			result.TimedOut = true
			result.TimedOutPhase = "publish"
		}
		result.Error = "publish: " + err.Error()
		s.log.Error("reload aborted", "stage", "publish", "error", err, "reload_id", req.ID)
		return
	}
	result.Published = true
	recordPublicationIdentity(&result, beforePublication, s.LiveSnapshot())
	result.PluginModules = plan.pluginChanges
	result.CacheCutover = plan.cacheCutover

	// Phases 8–10: activation and post-commit side effects. After Publish we
	// complete the minimum safe work even if the deadline has expired.
	if err := plan.Activate(); err != nil {
		// Activation failure after publish is non-recoverable; log only.
		s.log.Error("reload activate failed", "error", err, "reload_id", req.ID)
	}
	plan.RetireRemovedListeners()
	plan.FinalizeRuntimeState()
	plan.RetirePreparedRuntime()
	adminErr, onReloadErr := plan.PostCommit()
	if plan.waitEntryRetirements != nil {
		if req.Source == ReloadSourceAdmin || !plan.hasDeferredUnaryDrain {
			result.EntryRetirements = plan.waitEntryRetirements()
		} else {
			result.EntryRetirements = s.exchanges.LastRetirementResults()
			s.wg.Add(1)
			go func(waitFn func() []respwriter.EntryRetirementResult) {
				defer s.wg.Done()
				_ = waitFn()
			}(plan.waitEntryRetirements)
		}
	}

	result.CompletedAt = time.Now()
	result.DurationMS = time.Since(plan.start).Milliseconds()
	result.ServingVersion = plan.EffectiveVersion

	// Copy per-phase durations into the result so callers can observe them
	// (M-04: jul_reload_phase_duration_seconds metric). Values are in
	// milliseconds to match the JSON field name.
	if len(plan.phaseDurations) > 0 {
		result.PhaseDurations = make(map[string]int64, len(plan.phaseDurations))
		for k, v := range plan.phaseDurations {
			result.PhaseDurations[k] = v.Milliseconds()
		}
	}

	// HTTP subsystem result covers the publish/activate/retire work.
	result.HTTP = ReloadSubsystemResult{
		Status:     ReloadSubsystemOK,
		DurationMS: plan.phaseDurationMS("publish") + plan.phaseDurationMS("activate") + plan.phaseDurationMS("retire"),
	}

	// Stream subsystem result covers the post-commit hook (which reloads the
	// L4 stream proxy when configured).
	result.Stream = ReloadSubsystemResult{Status: ReloadSubsystemOK}
	if onReloadErr != nil {
		result.Stream = ReloadSubsystemResult{
			Status:     ReloadSubsystemFailed,
			DurationMS: plan.phaseDurationMS("post_commit"),
			Error:      onReloadErr.Error(),
		}
	}

	// Admin subsystem result covers RBAC policy update and live admin config
	// refresh. The OnReloaded hook in the app layer returns admin- and
	// stream-specific errors separately so a policy issue does not mask
	// stream status.
	result.Admin = ReloadSubsystemResult{Status: ReloadSubsystemOK}
	if adminErr != nil {
		result.Admin = ReloadSubsystemResult{
			Status:     ReloadSubsystemFailed,
			DurationMS: plan.phaseDurationMS("post_commit"),
			Error:      adminErr.Error(),
		}
	}

	switch {
	case onReloadErr != nil && adminErr != nil:
		result.Outcome = ReloadAppliedDegraded
		result.Error = "degraded: stream reload: " + onReloadErr.Error() + "; admin reload: " + adminErr.Error()
		s.log.Warn("reload completed with stream and admin errors", "stream_error", onReloadErr,
			"admin_error", adminErr, "reload_id", req.ID)
	case onReloadErr != nil:
		result.Outcome = ReloadAppliedDegraded
		result.Error = "degraded: stream reload: " + onReloadErr.Error()
		s.log.Warn("reload completed with stream error", "error", onReloadErr, "reload_id", req.ID)
	case adminErr != nil:
		result.Outcome = ReloadAppliedDegraded
		result.Error = "degraded: admin reload: " + adminErr.Error()
		s.log.Warn("reload completed with admin error", "admin_error", adminErr, "reload_id", req.ID)
	default:
		result.Outcome = ReloadAppliedLive
		s.log.Info("configuration reloaded", "duration_ms", result.DurationMS, "reload_id", req.ID)
	}

	if result.CacheCutover != nil && result.CacheCutover.InvalidationEffective != "effective" {
		result.Outcome = ReloadAppliedDegraded
		detail := "cache cutover " + result.CacheCutover.InvalidationEffective + "; " + result.CacheCutover.RecoveryGuidance
		result.HTTP.Status = ReloadSubsystemFailed
		result.HTTP.Error = detail
		if result.Error != "" {
			result.Error += "; "
		}
		result.Error += detail
	}

	if reloadContextTimedOut(reloadCtx) {
		result.TimedOut = true
		result.TimedOutPhase = "post_commit"
		// A timeout after Publish cannot roll back safely; report the reload
		// as degraded so operators know the final side effects are incomplete.
		if result.Outcome == ReloadAppliedLive {
			result.Outcome = ReloadAppliedDegraded
			result.Error = "degraded: reload timed out after Publish; activation/post-commit side effects may be incomplete"
		} else if result.Error != "" {
			result.Error += "; reload timed out after Publish"
		}
	}
}

func sanitizeManagedReloadErrors(result *ReloadResult) {
	if result.Error != "" {
		if result.FailedPhase != "" {
			result.Error = "reload failed during " + result.FailedPhase
		} else {
			result.Error = "reload completed with errors; inspect server logs"
		}
	}
	for _, subsystem := range []struct {
		name   string
		result *ReloadSubsystemResult
	}{
		{"HTTP", &result.HTTP},
		{"stream", &result.Stream},
		{"admin", &result.Admin},
	} {
		if subsystem.result.Error != "" {
			subsystem.result.Error = subsystem.name + " reload failed; inspect server logs"
		}
	}
}

// sendReloadResult sends r to ch without blocking. A nil or full channel is
// treated as a discarded result; the result is still stored in lastReload.
func (s *Server) sendReloadResult(ch chan<- ReloadResult, r *ReloadResult) {
	s.lastReload.Store(r)
	if s.OnReloadComplete != nil {
		source := r.Source.String()
		s.OnReloadComplete(source, string(r.Outcome), r.DurationMS)
	}
	if s.OnReloadResult != nil {
		s.OnReloadResult(*r)
	}
	if ch == nil {
		return
	}
	select {
	case ch <- *r:
	default:
		s.log.Warn("reload result channel was full; result discarded for caller", "reload_id", r.ID)
	}
}

// removeListener gracefully shuts down and forgets a listener.
func (s *Server) removeListener(addr string) {
	s.mu.Lock()
	entry := s.listeners[addr]
	delete(s.listeners, addr)
	s.mu.Unlock()
	if entry == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.shutdownTimeout())
	defer cancel()
	var drainWg sync.WaitGroup
	if s.exchanges != nil {
		drainWg.Add(1)
		go func() {
			defer drainWg.Done()
			s.exchanges.DrainAddr(ctx, addr)
		}()
	}
	if err := entry.httpd.Shutdown(ctx); err != nil {
		_ = entry.httpd.Close()
	}
	if entry.h3 != nil {
		_ = entry.h3.Close(ctx)
	}
	drainWg.Wait()
}

// drain gracefully shuts down all listeners within the shutdown timeout.
func (s *Server) drain() error {
	ctx, cancel := context.WithTimeout(context.Background(), s.shutdownTimeout())
	defer cancel()
	s.shutdownAll(ctx)
	s.drainLiveBackground()
	s.wg.Wait()
	s.log.Info("shutdown complete")
	return nil
}

// drainLiveBackground cancels and bounds the background work leased by the
// generation that is still live at shutdown. Listener shutdown drains requests,
// but leased work (cache stale revalidation) is by design not tied to a client
// connection, so shutdown owns it explicitly: it is canceled first and then
// awaited for at most the shutdown grace, after which the process proceeds
// regardless so shutdown can never wedge.
func (s *Server) drainLiveBackground() {
	g := s.handlers.Load()
	if g == nil || g.bg == nil {
		return
	}
	g.bg.Cancel()
	grace := s.shutdownTimeout()
	if !g.bg.Wait(grace) {
		s.log.Warn("shutdown: background operations did not finish within grace",
			"grace", grace, "generation", g.genID, "background_operations", g.bg.Active())
	}
}

func (s *Server) shutdownAll(ctx context.Context) {
	s.mu.Lock()
	entries := make([]*listenerEntry, 0, len(s.listeners))
	for _, e := range s.listeners {
		entries = append(entries, e)
	}
	s.mu.Unlock()
	var drainWg sync.WaitGroup
	if s.exchanges != nil {
		drainWg.Add(1)
		go func() {
			defer drainWg.Done()
			s.exchanges.DrainAll(ctx)
		}()
	}
	for _, e := range entries {
		if err := e.httpd.Shutdown(ctx); err != nil {
			s.log.Warn("graceful shutdown timed out; forcing close", "addr", e.addr, "error", err)
			_ = e.httpd.Close()
		}
		if e.h3 != nil {
			_ = e.h3.Close(ctx)
		}
	}
	drainWg.Wait()
}

func (s *Server) shutdownTimeout() time.Duration {
	if t := s.cfg.Global.ShutdownTimeout.Std(); t > 0 {
		return t
	}
	return 30 * time.Second
}

// uniqueListenAddrs returns the distinct listen addresses across server blocks,
// preserving first-seen order.
func uniqueListenAddrs(servers []config.ServerConfig) []string {
	seen := map[string]struct{}{}
	var addrs []string
	for _, srv := range servers {
		addr := config.CanonicalListenAddr(srv.Listen)
		if addr == "" {
			continue
		}
		if _, ok := seen[addr]; ok {
			continue
		}
		seen[addr] = struct{}{}
		addrs = append(addrs, addr)
	}
	return addrs
}

// http3Addrs returns the distinct listen addresses across server blocks that
// have HTTP/3 enabled, preserving first-seen order.
func http3Addrs(servers []config.ServerConfig) []string {
	seen := map[string]struct{}{}
	var addrs []string
	for _, srv := range servers {
		if srv.Listen == "" {
			continue
		}
		if srv.HTTP3 == nil || !srv.HTTP3.Enabled {
			continue
		}
		if _, ok := seen[srv.Listen]; ok {
			continue
		}
		seen[srv.Listen] = struct{}{}
		addrs = append(addrs, srv.Listen)
	}
	return addrs
}

func setOf(items []string) map[string]struct{} {
	m := make(map[string]struct{}, len(items))
	for _, it := range items {
		m[it] = struct{}{}
	}
	return m
}

// PreflightListeners validates that every listen address introduced by next
// and not already bound by the running server can actually be bound, so an
// apply that adds an unbindable address fails fast before the config is
// persisted. Only NEW addresses are probed: the running server still holds
// every address it already serves, so probing a bound address would fail with
// "address already in use" (a false positive).
//
// The boundAddrs set is authoritative runtime state (from LiveSnapshot),
// replacing the on-disk "old" config used previously (R9-04, R9-13). This
// closes the gap where an address removed from the running server but still
// present on disk would be skipped, causing a false negative or false positive.
//
// For server blocks that enable HTTP/3, the UDP side of the address is also
// probed via boundHTTP3, which records the addresses that already hold an
// active HTTP/3 (QUIC) listener. This prevents an apply that enables HTTP/3 on
// an address whose UDP port is already in use from being persisted (R10-07).
func PreflightListeners(boundAddrs, boundHTTP3 map[string]struct{}, next []config.ServerConfig) error {
	for _, addr := range uniqueListenAddrs(next) {
		if _, bound := boundAddrs[addr]; bound {
			continue
		}
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("listen address %s: %w", addr, err)
		}
		_ = ln.Close()
	}
	for _, addr := range http3Addrs(next) {
		if _, bound := boundHTTP3[addr]; bound {
			continue
		}
		pc, err := net.ListenPacket("udp", addr)
		if err != nil {
			return fmt.Errorf("http3 listen address %s (udp): %w", addr, err)
		}
		_ = pc.Close()
	}
	return nil
}

// PreflightRebindRequired reports whether moving from the live bound listener
// state to next changes a bind-time-frozen setting on an address that remains
// bound. It is the runtime-aware counterpart to ListenerRebindRequired, using
// the bound fingerprint captured at bind time as the old side so in-place
// file rotation is detected (R9-04, R9-13).
func PreflightRebindRequired(live LiveSnapshot, next *config.Config) (string, bool) {
	for _, addr := range uniqueListenAddrs(next.Servers) {
		info, bound := live.Listeners[addr]
		if !bound {
			continue // newly added address: bind() applies its settings fresh
		}
		if info.Fingerprint != listenerBindFingerprint(next, addr) {
			return fmt.Sprintf(
				"listener %s has bind-time settings (timeouts, header limits, h2c, HTTP/3, TLS, or mutual TLS) that changed; these are fixed when the listener binds and take effect on restart",
				addr,
			), true
		}
	}
	return "", false
}

func (s *Server) readHeaderTimeout(addr string) time.Duration {
	if srv := s.serverFor(addr); srv != nil && srv.ReadHeaderTimeout.Std() > 0 {
		return srv.ReadHeaderTimeout.Std()
	}
	return 10 * time.Second
}

func (s *Server) idleTimeout(addr string) time.Duration {
	if srv := s.serverFor(addr); srv != nil && srv.IdleTimeout.Std() > 0 {
		return srv.IdleTimeout.Std()
	}
	return 60 * time.Second
}

// readTimeout and writeTimeout default to 0 (no limit) so that long-lived
// streams (SSE, WebSocket, large transfers) are not severed; slowloris is
// mitigated by ReadHeaderTimeout. They are honored only when configured.
func (s *Server) readTimeout(addr string) time.Duration {
	if srv := s.serverFor(addr); srv != nil {
		return srv.ReadTimeout.Std()
	}
	return 0
}

func (s *Server) writeTimeout(addr string) time.Duration {
	if srv := s.serverFor(addr); srv != nil {
		return srv.WriteTimeout.Std()
	}
	return 0
}

// maxHeaderBytes caps request header size, defaulting to 1 MiB.
func (s *Server) maxHeaderBytes(addr string) int {
	if srv := s.serverFor(addr); srv != nil && srv.MaxHeaderBytes.Bytes() > 0 {
		return int(srv.MaxHeaderBytes.Bytes())
	}
	return 1 << 20
}

// serverFor returns the first server block bound to addr, or nil.
func (s *Server) serverFor(addr string) *config.ServerConfig {
	return config.ListenerServer(s.cfg.Servers, addr)
}
