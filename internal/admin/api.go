// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"

	"jul/internal/adminapi"
	"jul/internal/auth"
	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/rbac"
	"jul/internal/server"
	"jul/internal/upstream"
	"jul/internal/waf"
)

// UpstreamStatus is the console view of one upstream pool. The composition root
// adapts its internal pool snapshot into this shape so the admin package stays
// decoupled from the upstream package.
type UpstreamStatus struct {
	Name             string                     `json:"name"`
	Strategy         string                     `json:"strategy"`
	Backends         []BackendStatus            `json:"backends"`
	ServingDiscovery *DiscoveryObservation      `json:"serving_discovery,omitempty"`
	ServingGroup     string                     `json:"serving_group,omitempty"`
	Fallback         *adminapi.UpstreamFallback `json:"fallback,omitempty"`
}

// DescribeUpstreamFallback projects the same dispatch observation into the
// pool API, Console and Diagnose without inferring readiness from counts.
func DescribeUpstreamFallback(f *upstream.FallbackStatus) *adminapi.UpstreamFallback {
	if f == nil {
		return nil
	}
	return &adminapi.UpstreamFallback{
		Upstream: f.Upstream, State: f.State, ObservedAt: adminapi.Timestamp(f.ObservedAt),
		ActivatedAt: adminapi.Timestamp(f.ActivatedAt), PrimaryReadySince: adminapi.Timestamp(f.PrimaryReadySince),
		DiscoveryState: f.DiscoveryState, DiscoveryOutcome: string(f.DiscoveryOutcome),
	}
}

// DiscoveryObservation reports the last accepted result for a serving dynamic
// pool. A zero timestamp means at least one current worker has yet to succeed.
type DiscoveryObservation struct {
	LastSuccess time.Time `json:"last_success,omitzero"`
}

// BackendStatus is the console view of one backend within a pool.
type BackendStatus struct {
	Address string `json:"address"`
	Network string `json:"network,omitempty"`
	Weight  int    `json:"weight"`
	// State is the bounded reason this backend can or cannot take traffic:
	// available, circuit_open, circuit_half_open, health_unhealthy,
	// at_capacity or maintenance. It replaces a boolean that could not tell an
	// ejected backend from one whose circuit is open.
	State    string `json:"state"`
	Inflight int64  `json:"inflight"`
	Backup   bool   `json:"backup,omitempty"`
}

// CertStatus is the console view of one configured certificate. It never
// carries private-key material.
type CertStatus struct {
	Listen      string              `json:"listen,omitempty"`
	ServerNames []string            `json:"server_names"`
	Source      string              `json:"source"`
	State       string              `json:"state,omitempty"`
	Subject     string              `json:"subject,omitempty"`
	Issuer      string              `json:"issuer,omitempty"`
	DNSNames    []string            `json:"dns_names,omitempty"`
	NotBefore   time.Time           `json:"not_before,omitempty"`
	NotAfter    time.Time           `json:"not_after,omitempty"`
	Error       string              `json:"error,omitempty"`
	Variants    []CertVariantStatus `json:"variants,omitempty"`
}

// CertVariantStatus describes one automatically managed certificate key type.
type CertVariantStatus struct {
	Algorithm      string     `json:"algorithm"`
	State          string     `json:"state"`
	NotAfter       *time.Time `json:"not_after,omitempty"`
	Error          string     `json:"error,omitempty"`
	CleanupWarning string     `json:"cleanup_warning,omitempty"`
}

// handleUpstreams, handleCerts, handleStatus, and the runtime feature-status
// projection live in api_status.go. The setup-wizard config generators
// (handleWizard, wizardAppConfig, handleWizardGenerate) live in api_wizard.go.
// The console view types below are shared by those handlers and by the
// composition-root adapters (internal/app).

// methodNotAllowed writes a 405 with the permitted method advertised.
func methodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	http.Error(w, "405 Method Not Allowed", http.StatusMethodNotAllowed)
}

// ── Console v2 API handlers ─────────────────────────────────────────────────

// withConfig wraps a handler that needs a parsed config. When LoadConfig is
// unavailable it returns a clean empty-state response.
func (s *Server) withConfig(next func(*config.Config, http.ResponseWriter)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		if s.deps.LoadConfig == nil {
			writeJSON(w, http.StatusOK, map[string]any{"loaded": false})
			return
		}
		cfg, err := s.deps.LoadConfig()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		next(cfg, w)
	}
}

const pendingRestartProjectionTTL = 15 * time.Second

func pendingRestartFileStamp(path string) (exists bool, size, modTime int64) {
	info, err := os.Stat(path)
	if err != nil {
		return false, 0, 0
	}
	return true, info.Size(), info.ModTime().UnixNano()
}

func (s *Server) runtimePendingRestart(live server.LiveSnapshot) []string {
	exists, size, modTime := pendingRestartFileStamp(s.deps.ConfigPath)

	s.pendingRestartMu.Lock()
	value := append([]string(nil), s.pendingRestartValue...)
	stale := s.pendingRestartCheckedAt.IsZero() ||
		time.Since(s.pendingRestartCheckedAt) >= pendingRestartProjectionTTL ||
		s.pendingRestartGeneration != live.Generation ||
		s.pendingRestartFileExists != exists ||
		s.pendingRestartFileSize != size ||
		s.pendingRestartFileModTimeNS != modTime
	refresh := stale && !s.pendingRestartRefreshing
	if refresh {
		s.pendingRestartRefreshing = true
	}
	s.pendingRestartMu.Unlock()

	if refresh {
		go func() {
			subsystems := s.deps.PendingRestartCheck(live)
			s.pendingRestartMu.Lock()
			s.pendingRestartValue = append([]string(nil), subsystems...)
			s.pendingRestartCheckedAt = time.Now()
			s.pendingRestartGeneration = live.Generation
			s.pendingRestartFileExists = exists
			s.pendingRestartFileSize = size
			s.pendingRestartFileModTimeNS = modTime
			s.pendingRestartRefreshing = false
			s.pendingRestartMu.Unlock()
		}()
	}
	return value
}

func (s *Server) runtimeAuthority(live server.LiveSnapshot) *ConfigAuthorityStatus {
	if s.deps.AuthorityOverviewInitial == nil {
		status := s.deps.Authority()
		return &status
	}
	exists, size, modTime := pendingRestartFileStamp(s.deps.ConfigPath)

	s.authorityMu.Lock()
	value, ready := s.authorityValue, s.authorityReady
	stale := s.authorityCheckedAt.IsZero() ||
		time.Since(s.authorityCheckedAt) >= pendingRestartProjectionTTL ||
		s.authorityGeneration != live.Generation ||
		s.authorityFileExists != exists ||
		s.authorityFileSize != size ||
		s.authorityFileModTimeNS != modTime
	refresh := stale && !s.authorityRefreshing
	if refresh {
		s.authorityRefreshing = true
	}
	s.authorityMu.Unlock()

	if refresh {
		go func() {
			status := s.deps.Authority()
			s.authorityMu.Lock()
			s.authorityValue = status
			s.authorityReady = true
			s.authorityCheckedAt = time.Now()
			s.authorityGeneration = live.Generation
			s.authorityFileExists = exists
			s.authorityFileSize = size
			s.authorityFileModTimeNS = modTime
			s.authorityRefreshing = false
			s.authorityMu.Unlock()
		}()
	}
	if !ready {
		return nil
	}
	return &value
}

func (s *Server) handleRuntimeOverview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	status := []FeatureStatus{}
	var certRisk *CertRiskProjection
	cfg, effective := s.servingStatusConfigs(nil)
	if cfg == nil && s.deps.LoadConfig != nil {
		if fallback, err := s.deps.LoadConfig(); err == nil && fallback != nil {
			cfg, effective = s.servingStatusConfigs(fallback)
		}
	}
	if cfg != nil {
		status = s.runtimeStatus(cfg)
		var certs []CertStatus
		if s.deps.Certs != nil {
			certs = s.deps.Certs()
		}
		certRisk = projectCertRisk(projectTLS(cfg, effective, certs))
	}
	out := RuntimeOverview{
		Product:  s.deps.Product,
		Version:  s.deps.Version,
		BootID:   s.bootID(),
		Status:   status,
		CertRisk: certRisk,
	}
	live := s.liveSnapshot()
	inspection, err := s.currentInspectionStatus(r, live)
	if err != nil {
		out.InspectionError = "could not report plugin guest capacity"
	} else {
		out.Inspection = inspection
	}
	if s.deps.PendingRestartCheck != nil {
		if subsystems := s.runtimePendingRestart(live); len(subsystems) > 0 {
			out.PendingRestart = subsystems
		}
	}
	// Structured managed planned-restart status (P2-04). Present only when a
	// managed staged restart is pending; supplements the flat subsystem list.
	if s.deps.PendingRestartOverview != nil {
		out.PendingRestartStatus = s.deps.PendingRestartOverview()
	} else if s.deps.PendingRestart != nil {
		out.PendingRestartStatus = s.deps.PendingRestart()
	}
	// Last correlated reload result (P2-04).
	if s.deps.LastReload != nil {
		out.LastReload = s.deps.LastReload()
	}
	// Terminal managed-apply outcome including async restoration (H-05).
	if s.deps.LastManagedApply != nil {
		out.LastManagedApply = s.deps.LastManagedApply()
	}
	// Advisory, non-readiness managed-apply finalization health (WS02 §3.9).
	// Surfaced independently of AdminHealth so a finalization degradation is
	// visible in the Overview without ever gating /readyz.
	if s.deps.ManagedApplyFinalizationHealth != nil {
		out.ManagedApplyFinalization = s.deps.ManagedApplyFinalizationHealth()
	}
	if s.deps.Stats != nil {
		out.Stats = s.deps.Stats()
	}
	if s.deps.TrafficSources != nil {
		out.TrafficSources = s.deps.TrafficSources()
	}
	if s.deps.StreamStatus != nil {
		out.StreamStatus = s.deps.StreamStatus()
	}
	if s.audit != nil {
		out.AuditSink = s.audit.statusReport()
	}
	// Admin subsystem health is surfaced only when degraded (F-05).
	out.AdminHealth = s.adminHealthProjection()
	out.AdminRuntime = s.adminRuntimeStatus(r)
	if s.deps.Authority != nil {
		out.Authority = s.runtimeAuthority(live)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleRoutes(w http.ResponseWriter, r *http.Request) {
	s.withConfig(func(c *config.Config, w http.ResponseWriter) {
		// X-Jul-Config-Version reports the same revision identifier a
		// structured patch preview returns as base_version, so the Console
		// can detect a revision-bound (ID-less) stored route selection has
		// gone stale (ADR 0019 §8) without a second, heavier patch-preview
		// round trip. Best-effort: a marshal failure just omits the header,
		// it never fails the request routes are actually needed for.
		if raw, err := config.Marshal(c); err == nil {
			w.Header().Set("X-Jul-Config-Version", configVersion(raw))
		}
		routes := projectRoutes(c)
		projectServingRoutePacing(routes, s.liveSnapshot())
		if id, ok := rbac.IdentityFromContext(r.Context()); ok && !id.Has(rbac.ConfigRead) {
			for i := range routes {
				for j := range routes[i].Locations {
					if routes[i].Locations[j].WAF != nil {
						w := *routes[i].Locations[j].WAF
						w.Exceptions = nil
						w.DirectivesFiles = nil
						w.InlineRules = ""
						routes[i].Locations[j].WAF = &w
					}
				}
			}
		}
		writeJSON(w, http.StatusOK, routes)
	})(w, r)
}

func (s *Server) handleApps(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	if s.deps.LoadConfig == nil {
		writeJSON(w, http.StatusOK, map[string]any{"loaded": false})
		return
	}
	cfg, err := s.deps.LoadConfig()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	ups := map[string]UpstreamStatus{}
	if s.deps.Upstreams != nil {
		for _, u := range s.deps.Upstreams() {
			ups[u.Name] = u
		}
	}
	writeJSON(w, http.StatusOK, projectApps(cfg, ups))
}

func (s *Server) handleTLS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	cfg, effective := s.servingStatusConfigs(nil)
	if cfg == nil && s.deps.LoadConfig != nil {
		if fallback, err := s.deps.LoadConfig(); err == nil && fallback != nil {
			cfg, effective = s.servingStatusConfigs(fallback)
		}
	}
	if cfg == nil {
		writeJSON(w, http.StatusOK, []CertProjection{})
		return
	}
	var certs []CertStatus
	if s.deps.Certs != nil {
		certs = s.deps.Certs()
	}
	writeJSON(w, http.StatusOK, projectTLS(cfg, effective, certs))
}

func (s *Server) handleSecurity(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	if s.deps.LoadConfig == nil && s.deps.ReadConfigRaw == nil {
		writeJSON(w, http.StatusOK, map[string]any{"loaded": false})
		return
	}
	// Selectors and their CAS fence must describe the same editable revision.
	// Reuse the raw-first snapshot owner; never project one read and attach a
	// newer version from another read, even when an apply races this request.
	state, err := s.currentWriteState(false)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "the editable configuration is unavailable",
		})
		return
	}
	c := state.Config
	sp := projectSecurityWithVersions(c, s.deps.WAFCompiled, s.deps.EffectiveVersions)
	sp.BaseVersion = state.Version
	if id, ok := rbac.IdentityFromContext(r.Context()); ok && !id.Has(rbac.ConfigRead) {
		// Lower-privilege status:read callers (such as auditor) receive
		// bounded serving counts in WAFEffective without configuration-owned
		// exception rationale/owner/reference metadata or rule file paths (#631).
		sp.WAFExceptions = nil
		sp.WAFDirectivesFiles = nil
		sp.WAFInlineRules = ""
		sp.WAFRoutes = nil
		for i := range sp.LocationWAFs {
			sp.LocationWAFs[i].Exceptions = nil
			sp.LocationWAFs[i].DirectivesFiles = nil
			sp.LocationWAFs[i].InlineRules = ""
			sp.LocationWAFs[i].Methods = nil
			sp.LocationWAFs[i].Predicates = ""
			sp.LocationWAFs[i].CanonicalPredicates = ""
		}
	}
	// Overlay the real serving posture from the installed auth snapshot so a
	// staged-but-not-live policy is never shown as active (N-03).
	sp.RBAC = s.rbacPosture(c)
	if s.deps.WAFEffective != nil {
		eff := s.deps.WAFEffective()
		if eff != nil {
			if id, ok := rbac.IdentityFromContext(r.Context()); ok && !id.Has(rbac.ConfigRead) {
				cp := *eff
				cp.ServingRoutes = nil
				eff = &cp
			}
		}
		sp.WAFEffective = eff
	}
	// Overlay the running process's bounded egress block tally (P4-01); the
	// pure config projection only knows enabled/rule-count.
	if s.deps.EgressBlocked != nil {
		for _, b := range s.deps.EgressBlocked() {
			sp.Egress.RecentBlocked = append(sp.Egress.RecentBlocked, EgressBlockedCount{
				Subsystem: b.Subsystem,
				Reason:    b.Reason,
				Count:     b.Count,
			})
		}
	}
	writeJSON(w, http.StatusOK, sp)
}

func (s *Server) handleTrafficControls(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	// Inspection-only users must be able to load the Console view without
	// acquiring config/status permissions or reading the editable config at all.
	if id, ok := rbacIdentityFromRequest(r); ok && !id.Legacy {
		broad := false
		for _, permission := range trafficControlsProjectionPermissions {
			broad = broad || id.Has(permission)
		}
		if !broad {
			writeJSON(w, http.StatusOK, map[string]bool{"inspection_only": true})
			return
		}
	}

	// Project the authoritative editable baseline. When a managed planned-restart
	// candidate exists, currentWriteState selects that staged disk configuration
	// rather than falsely presenting the currently serving runtime as editable.
	state, err := s.currentWriteState(false)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "the editable configuration is unavailable",
		})
		return
	}
	projection := projectIssue81TrafficControls(state.Config)
	projection.ConfigAuthority = s.currentAuthority().Mode
	if id, ok := rbac.IdentityFromContext(r.Context()); (!ok || id.Has(rbac.StatusRead)) && s.deps.DownloadPacingSnapshot != nil {
		pacing := s.deps.DownloadPacingSnapshot()
		projection.DownloadPacingRuntime = &DownloadPacingRuntimeProjection{
			Enabled: pacing.Enabled, PostRoutes: downloadPacingPostRouteCount(s.servingStatusConfig(state.Config)),
			LendUnusedCapacity: pacing.LendUnusedCapacity,
			RateBytesPerSecond: pacing.RateBytesPerSecond, BurstBytes: pacing.BurstBytes,
			AvailableBytes: pacing.AvailableBytes, Waiters: pacing.Waiters, Outstanding: pacing.Outstanding,
			ReservedBytes: pacing.ReservedBytes, ChargedBytes: pacing.ChargedBytes, Waits: pacing.Waits,
			QueueRejected: pacing.QueueRejected, PostAdmissionRefusals: pacing.PostAdmissionRefusals,
			Subpools: projectPacingSubpoolRuntime(pacing.Subpools),
		}
	}
	if id, ok := rbac.IdentityFromContext(r.Context()); (!ok || id.Has(rbac.StatusRead)) && s.deps.UploadPacingSnapshot != nil {
		pacing := s.deps.UploadPacingSnapshot()
		projection.UploadPacingRuntime = &UploadPacingRuntimeProjection{
			Enabled: pacing.Enabled, Routes: uploadPacingRouteCount(s.servingStatusConfig(state.Config)),
			LendUnusedCapacity: pacing.LendUnusedCapacity,
			RateBytesPerSecond: pacing.RateBytesPerSecond, BurstBytes: pacing.BurstBytes,
			AvailableBytes: pacing.AvailableBytes, Waiters: pacing.Waiters, Outstanding: pacing.Outstanding,
			ReservedBytes: pacing.ReservedBytes, ChargedBytes: pacing.ChargedBytes, Waits: pacing.Waits,
			QueueRejected: pacing.QueueRejected, Refusals: pacing.UploadRefusals, Failures: pacing.UploadFailures,
			Subpools: projectPacingSubpoolRuntime(pacing.Subpools),
		}
	}
	if id, ok := rbac.IdentityFromContext(r.Context()); !ok || id.Has(rbac.ConfigRaw) {
		projection.BaseVersion = state.Version
	}
	writeJSON(w, http.StatusOK, projection)
}

// handleConfigValidate accepts a candidate config and returns structured
// human-readable validation errors without persisting anything. POST /api/config/validate
func (s *Server) handleConfigValidate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	body, err := readBoundedBody(r, 1<<20)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, validationErrorResponse{OK: false, Message: err.Error()})
		return
	}
	// Validation is a pure function of the candidate bytes: parse + validate
	// with no persistence and no reload. It must never call WriteConfigRaw,
	// which would briefly apply (and reload) the draft as live configuration.
	// This keeps /api/config/validate side-effect-free and safe under
	// concurrent validate/apply requests.
	if err := validateRaw(r.Context(), body); err != nil {
		writeJSON(w, http.StatusOK, validationErrorResponse{
			OK:      false,
			Message: "The draft configuration contains errors.",
			Errors:  secretSafeRawValidationErrors(err),
		})
		return
	}
	writeJSON(w, http.StatusOK, validationErrorResponse{OK: true, Message: "Configuration is valid."})
}

// validateRaw parses and fully validates candidate configuration bytes without
// mutating any runtime state. It mirrors the parse+validate that a write path
// performs internally, minus persistence and reload, so callers can check a
// draft safely and idempotently.
func validateRaw(ctx context.Context, body []byte) error {
	cfg, err := config.Parse(body)
	if err != nil {
		return err
	}
	candidate, err := config.NewCandidateContext(ctx, cfg)
	if err != nil {
		return err
	}
	return validateEffectiveConfig(ctx, candidate.Effective)
}

// validateEffectiveConfig performs the side-effect-free validation/build
// preflight against an already-resolved effective configuration. The patch
// batch executor uses this helper so each candidate resolves secrets exactly
// once, while /api/config/validate reaches the same checks through validateRaw.
func validateEffectiveConfig(ctx context.Context, effective *config.Config) error {
	if effective == nil {
		return errors.New("effective configuration is nil")
	}
	// Work on a private copy because validators are not allowed to mutate the
	// immutable candidate retained by the managed-apply request context.
	cfg, err := effective.Clone()
	if err != nil {
		return err
	}
	if err := config.Validate(cfg); err != nil {
		return err
	}
	return validateRuntimeComponents(ctx, cfg)
}

// validateRuntimeComponents dry-runs runtime components that can reject a
// reload after structural validation. It preserves the existing build-tag
// behavior and never publishes handlers, redaction state, or policies.
func validateRuntimeComponents(ctx context.Context, cfg *config.Config) error {
	if !waf.Compiled {
		if err := waf.Check(cfg); err != nil {
			return err
		}
	} else {
		for i := range cfg.Servers {
			for j := range cfg.Servers[i].Locations {
				loc := cfg.Servers[i].Locations[j]
				wcfg, ok := effectiveWAF(cfg, loc)
				if !ok {
					continue
				}
				fw, err := waf.New(ctx, wcfg, waf.Options{MetadataOnly: true})
				if err != nil {
					return fmt.Errorf("waf: %w", err)
				}
				_ = fw.Close()
			}
		}
	}
	for i := range cfg.Servers {
		for j := range cfg.Servers[i].Locations {
			loc := cfg.Servers[i].Locations[j]
			if loc.Auth == nil {
				continue
			}
			if _, err := auth.New(ctx, *loc.Auth, auth.Options{
				Principal: auth.PrincipalOptionsFromConfig(loc.Auth.QuotaPrincipal),
			}); err != nil {
				return fmt.Errorf("auth: %w", err)
			}
		}
	}
	if cfg.Compression.IsEnabled() {
		if _, err := middleware.NewCompression(middleware.CompressionOptions{
			Encoders: cfg.Compression.Encoders,
			Level:    cfg.Compression.Level,
			MinSize:  cfg.Compression.MinSize.Bytes(),
			Types:    cfg.Compression.Types,
		}); err != nil {
			return fmt.Errorf("compression: %w", err)
		}
	}
	return nil
}

// effectiveWAF resolves the WAF policy for a location: the location override
// when present, otherwise the global policy. The bool reports whether an
// enabled policy applies.
func effectiveWAF(c *config.Config, loc config.LocationConfig) (config.WAFConfig, bool) {
	if loc.WAF != nil {
		return *loc.WAF, loc.WAF.Enabled
	}
	return c.WAF, c.WAF.Enabled
}

// handleConfigDiff accepts a candidate config and returns a structured diff
// against the current running config. POST /api/config/diff
func (s *Server) handleConfigDiff(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	if !prepareCacheCutoverRequest(w, r, "", r.URL.Query().Get("mode")) {
		return
	}
	if s.deps.LoadConfig == nil {
		http.Error(w, "501 Not Implemented", http.StatusNotImplemented)
		return
	}
	before, err := s.deps.LoadConfig()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "cannot load current config: " + err.Error()})
		return
	}
	body, err := readBoundedBody(r, 1<<20)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	after, err := config.Parse(body)
	if err != nil {
		writeJSON(w, http.StatusOK, validationErrorResponse{
			OK:      false,
			Message: "The draft is not valid TOML / config.",
			Errors:  humanizeErr(err.Error()),
		})
		return
	}
	callerHasRaw := true
	if id, ok := rbac.IdentityFromContext(r.Context()); ok {
		callerHasRaw = id.Has(rbac.ConfigRaw)
	}
	var moduleDigests map[string]string
	beforeEff, _ := s.patchRuntimeBaseline(nil, before, &moduleDigests)
	var afterEff *config.Config
	if cand, candErr := config.NewCandidateContext(r.Context(), after); candErr == nil {
		afterEff = cand.Effective
	}
	diff := s.runtimeConfigDiff(r.Context(), before, after, beforeEff, afterEff, observeCutoverModules(r.Context(), afterEff, moduleDigests))
	sharing := s.BuildSharingPlanReport(before, beforeEff, after, afterEff, true, nil, callerHasRaw)
	diff.Sharing = &sharing
	writeJSON(w, http.StatusOK, diff)
}

// ErrRestartRequired marks a configuration apply that is valid but cannot be
// hot-applied because it changes a setting fixed at process start (currently the
// ACME issued-domain set and issuer). The composition root's write path returns
// it — wrapped with a human-readable reason — instead of writing the file; the
// apply handlers map it to a 409 carrying restart_required:true so the UI can
// tell the operator a restart is needed rather than reporting a save.
var ErrRestartRequired = errors.New("restart required")

// restartRequiredResponse is the body returned when an apply is valid but cannot
// take effect without a restart. The write was NOT performed, so the live config
// is unchanged; the operator must restart for the change to apply.
type restartRequiredResponse struct {
	OK              bool   `json:"ok"`
	RestartRequired bool   `json:"restart_required"`
	Message         string `json:"message"`
}

// writeRestartRequired emits the shared restart-required response and audits the
// refusal. action is the audit verb of the calling write path (e.g.
// "config.apply" or "config.patch").
func (s *Server) writeRestartRequired(w http.ResponseWriter, r *http.Request, action string, err error) {
	s.recordAudit(r, action, "config", "failure", "rejected: restart required")
	s.emit("config", "apply_failed", "warn", "Configuration apply needs a restart to take effect; no change was applied.")
	writeJSON(w, http.StatusConflict, restartRequiredResponse{
		OK:              false,
		RestartRequired: true,
		Message:         restartRequiredMessage(err),
	})
}

// restartRequiredMessage renders the operator-facing message for a restart
// required error, stripping the sentinel prefix so only the reason shows.
func restartRequiredMessage(err error) string {
	msg := strings.TrimSpace(strings.TrimPrefix(err.Error(), ErrRestartRequired.Error()+":"))
	if msg == "" {
		msg = "This change requires a server restart to take effect."
		return msg
	}
	return "This change requires a server restart to take effect: " + msg + "."
}

// handleConfigApply is the authoritative v2 write path: validate → snapshot →
// write (which triggers reload) → return post-apply runtime delta.
//
// Truthfulness contract: WriteConfigRaw runs the composition root's full apply
// preflight (deep validation; a dry-run build of every runtime builder that can
// fail — WAF, auth, compression, the WASM plugin set, and the L4 stream route
// set; plus a bind-probe of every newly added HTTP and stream listen address)
// BEFORE persisting the file. A configuration that passes therefore cannot fail
// the subsequent build or fail to bind, so the only remaining gap between
// "saved" and "serving" is the asynchronous reload itself. The response and
// audit/timeline copy say "saved; reloading" rather than the past-tense
// "reloaded" so the operator is not told the live runtime switched at a moment
// when the swap may still be in flight. See docs/reload-semantics.md.
// POST /api/config/apply
// applyRequestContext extracts the authenticated identity and source IP from
// an admin request so it can be threaded through to the coordinator's async
// finalizer for attribution in the terminal audit event (H-05).
func applyRequestContext(r *http.Request, op ApplyOperation) ApplyRequestContext {
	var keepOpen []string
	if r != nil && r.URL != nil {
		for _, raw := range append(r.URL.Query()["keep_open_entries"], r.URL.Query()["keep_open"]...) {
			for _, part := range strings.Split(raw, ",") {
				if trimmed := strings.TrimSpace(part); trimmed != "" {
					keepOpen = append(keepOpen, trimmed)
				}
			}
		}
	}
	ctx := ApplyRequestContext{
		Operation:       op,
		Resource:        "config",
		SourceIP:        adminClientIP(r),
		Idempotency:     v1IdempotencyFromRequest(r),
		KeepOpenEntries: keepOpen,
		CacheCutover:    config.CacheCutoverMode(r.Context()),
		StartedAt:       time.Now().UTC(),
		RequestContext:  r.Context(),
	}
	if id, ok := rbac.IdentityFromContext(r.Context()); ok {
		ctx.Actor, ctx.TokenID = auditIdentityFields(id)
		ctx.TokenDigest = id.TokenDigest
	}
	return ctx
}

func (s *Server) handleConfigApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	if !prepareCacheCutoverRequest(w, r, "", r.URL.Query().Get("mode")) {
		return
	}
	if s.denyIfFileOwned(w, r, string(ApplyOperationConfigApply)) {
		return
	}
	if !requireCacheCutoverSupport(w, r, s.deps.ApplyConfigRaw != nil) {
		return
	}
	reqCtx := applyRequestContext(r, ApplyOperationConfigApply)
	s.bindManagedApplyDeadline(&reqCtx)
	// Prefer the new correlated apply path; fall back to the legacy
	// WriteConfigRaw closure for tests and callers that have not migrated.
	applyRaw := s.deps.ApplyConfigRaw
	if applyRaw == nil && s.deps.WriteConfigRaw != nil {
		applyRaw = func(_ ApplyRequestContext, data []byte, mode string) (ConfigApplyResult, error) {
			if err := s.deps.WriteConfigRaw(data); err != nil {
				result := ConfigApplyResult{OK: false, Mode: mode, Message: err.Error()}
				if errors.Is(err, ErrRestartRequired) {
					result.RestartRequired = true
					return result, nil
				}
				return result, err
			}
			return ConfigApplyResult{
				OK:             true,
				Mode:           mode,
				Version:        configVersion(data),
				ServingVersion: s.servingVersion(),
				Message:        "Configuration validated and saved.",
			}, nil
		}
	}
	if applyRaw == nil {
		http.Error(w, "501 Not Implemented", http.StatusNotImplemented)
		return
	}
	body, err := readBoundedBody(r, 1<<20)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	// Serialize with the structured-patch apply path so concurrent writes cannot
	// interleave (P2-12): the snapshot, write, and history record are atomic.
	s.applyMu.Lock()
	defer s.applyMu.Unlock()

	// M-06: Fail-closed prerequisite check using shared currentWriteState helper.
	// A failure to obtain the current configuration MUST block every apply,
	// regardless of whether base_version was supplied: otherwise the optimistic-
	// concurrency and self-lockout checks below would be silently skipped on a
	// transient load error, letting a reachability-changing edit through without
	// confirmation. This handles both checks atomically against one immutable
	// baseline, avoiding multiple LoadConfig calls and inconsistent handling.
	curState, err := s.currentWriteState(false)
	if err != nil {
		s.recordAudit(r, "config.apply", "config", "failure", "rejected: cannot load current configuration: "+err.Error())
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "cannot load current configuration: " + err.Error()})
		return
	}
	reqCtx.Baseline = &curState
	currentEffective := bindEffectiveBaseline(s, &reqCtx, curState.Config)

	// Optimistic concurrency: when the client sends the base_version it read the
	// config at, reject the write with 409 if the live config changed since, so a
	// stale raw edit cannot silently clobber a concurrent change. An empty
	// base_version skips the check (an explicit force-apply). The version basis is
	// the canonical marshaled form, identical to the structured-patch path, so a
	// base_version from either editor is interchangeable.
	if baseVersion := r.URL.Query().Get("base_version"); baseVersion != "" {
		if baseVersion != curState.Version {
			s.recordAudit(r, "config.apply", "config", "failure", "rejected: base version stale (concurrent change)")
			writeJSON(w, http.StatusConflict, conflictResponse{
				OK:             false,
				Conflict:       true,
				Message:        "The configuration changed since this edit was prepared; reload and try again.",
				CurrentVersion: curState.Version,
			})
			return
		}
	}

	// Parse the candidate exactly once and run every prerequisite check against
	// that single immutable value plus the immutable baseline in curState
	// (M-06). A parse error is left to the normal validation path in applyRaw,
	// which reports it without persisting anything.
	candidate, parseErr := config.Parse(body)
	var effectiveCandidate *config.Candidate
	if parseErr == nil && candidate != nil {
		opCtx, cancel := managedApplyPrePersistenceContext(reqCtx, r.Context())
		defer cancel()
		effectiveCandidate, parseErr = prepareMutationCandidateContext(opCtx, &reqCtx, candidate)
	}

	// Object-level admin:manage guard (P3-02 / Wave 1): any change in the
	// [admin] subtree requires admin:manage in addition to config:apply.
	// Authorize the single parsed candidate against the immutable baseline so
	// the decision cannot be aliased by a shared LoadConfig pointer (C-01).
	//
	// Authorization MUST precede the reachability/self-lockout confirmation
	// below: an unauthorized caller must be rejected with 403 regardless of
	// whether the change happens to touch admin reachability. Running the
	// confirmation first would leak a 409 "needs confirmation" to a caller who
	// is not even permitted to make the change, and would let a role-escalation
	// attempt be classified as a self-lockout instead of an authorization
	// failure (finding: RBAC same-count role escalation must be 403, not 409).
	if parseErr == nil && effectiveCandidate != nil {
		if !s.authorizeConfigTransition(w, r, "config.apply", currentEffective, effectiveCandidate.Effective) {
			return
		}
	}

	// Self-lockout guard: refuse an apply that would change how the operator
	// reaches the admin console (disabling admin, moving its listen address,
	// rotating its token, disabling the web console, or invalidating the current
	// operator's RBAC credential) unless the client explicitly confirms with
	// ?confirm_admin=true. This stops an operator from silently locking
	// themselves out with a single raw edit — the one change that no rollback
	// can undo from the console, because the console would be gone. The current
	// configuration was obtained fail-closed above, so a missing baseline can
	// never silently skip this check.
	if r.URL.Query().Get("confirm_admin") != "true" && parseErr == nil && effectiveCandidate != nil {
		id, _ := rbacIdentityFromRequest(r)
		if changes := s.reachabilityChanges(currentEffective, effectiveCandidate.Effective, id); len(changes) > 0 {
			s.recordAudit(r, "config.apply", "config", "failure", "rejected: admin-reachability change needs confirmation")
			s.emit("config", "apply_failed", "warn", "Configuration apply would change admin access and was held for confirmation.")
			writeJSON(w, http.StatusConflict, adminGuardResponse{
				OK:          false,
				AdminChange: true,
				Message:     "This change affects how you reach the admin console; re-apply with confirmation to proceed.",
				Changes:     changes,
			})
			return
		}
	}

	// Snapshot the current config before applying so the apply is reversible.
	prev := curState.Raw

	mode := r.URL.Query().Get("mode")
	switch mode {
	case "", "hot":
		mode = "hot"
	case "stage_restart":
		// valid
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": fmt.Sprintf("unknown apply mode %q; valid values: hot, stage_restart", mode),
		})
		return
	}
	result, err := applyRaw(reqCtx, body, mode)
	if err != nil {
		s.recordAudit(r, "config.apply", "config", "failure", "coordinator error: "+err.Error())
		status := configApplyErrorStatus(result, err)
		if status == http.StatusServiceUnavailable {
			if result.Reload != nil && result.Reload.FailedPhase == "enqueue" {
				s.emit("config", "apply_failed", "error", result.Message)
			} else {
				s.emit("config", "apply_failed", "error", "Configuration storage could not be verified; no change was written.")
			}
			writeJSON(w, status, result)
			return
		}
		s.emit("config", "apply_failed", "error", "Configuration apply coordinator failed.")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	if result.RestartRequired {
		// Return the full structured result at 409 so the client receives
		// can_stage, subsystem list, and version context — not just a
		// plain message. The TypeScript client already parses restart_required
		// from this shape.
		s.recordAudit(r, "config.apply", "config", "failure",
			"rejected: restart required (can_stage="+strconv.FormatBool(result.CanStage)+")")
		s.emit("config", "apply_failed", "warn",
			"Configuration apply needs a restart to take effect; no change was applied.")
		writeJSON(w, http.StatusConflict, result)
		return
	}
	if len(result.ValidationErrors) > 0 {
		s.recordAudit(r, "config.apply", "config", "failure", "rejected: validation failed")
		s.emit("config", "apply_failed", "warn", "Configuration apply rejected: validation failed.")
		writeJSON(w, http.StatusBadRequest, validationErrorResponse{
			OK:           false,
			Message:      result.Message,
			Errors:       humanizeErr(strings.Join(result.ValidationErrors, "\n")),
			DiagnosisRef: s.retainPreflightDiagnosis(r, result.PreflightPluginFailure),
		})
		return
	}

	if result.TimedOutPhase != "" {
		// AC-08 / defect 9: a preflight timeout before persistence records a
		// dedicated failure audit naming the timed-out phase. The shared status
		// mapping below writes the 504 Gateway Timeout; nothing was persisted.
		s.recordTimeoutAudit(r, reqCtx.Operation, result)
	}

	if result.OK && isTerminalApplyResult(result) {
		// AC-05: when the managed coordinator records history at
		// terminalization, do not double-record here.
		if !s.deps.ManagedHistoryActive {
			s.recordHistory(prev)
		}
		// Use distinct audit/timeline events for stage_restart vs hot apply so
		// the timeline clearly distinguishes which transaction type ran.
		// StagedRestartIsUpdate is set by the serve.go closure BEFORE the apply
		// so we get the correct created/updated distinction without re-reading
		// disk state post-apply (M-04 fix).
		if mode == "stage_restart" {
			// StagedRestartIsUpdate is set by the coordinator based on whether a
			// managed staged restart was already pending when the apply ran (H-03).
			if result.StagedRestartIsUpdate {
				s.recordAudit(r, "config.stage_restart.updated", "config", "success",
					"staged configuration updated for next process restart")
				s.emit("config", "stage_restart_updated", "info",
					"Staged configuration updated; previous staged config replaced.")
			} else {
				s.recordAudit(r, "config.stage_restart.created", "config", "success",
					"configuration staged for next process restart")
				s.emit("config", "stage_restart_created", "info",
					"Configuration validated and staged for the next process restart.")
			}
		} else {
			s.recordAudit(r, "config.apply.accepted", "config", "success",
				"configuration validated and saved")
			s.emit("config", "apply", "info", "Configuration validated and saved.")
		}
	} else if !result.Restored && result.RestoreError != "" {
		// Restoration was attempted but failed; emit a distinct audit/timeline
		// event so operators can detect that the rejected candidate remains on
		// disk (F-03).
		s.recordAudit(r, "config.apply.restoration_failed", "config", "failure",
			"candidate rejected but restoration failed: "+result.RestoreError)
		s.emit("config", "apply_restoration_failed", "error",
			"Configuration apply was rejected and restoration to the previous configuration failed.")
	}

	status := configApplyResultStatus(result)
	writeJSON(w, status, result)
}

func bindEffectiveBaseline(s *Server, ctx *ApplyRequestContext, fallback *config.Config) *config.Config {
	if effective := s.bindMutationRuntime(ctx); effective != nil {
		return effective
	}
	return fallback
}

// adminGuardResponse is the 409 body when an apply would change a setting that
// governs admin reachability (disabling the admin interface, changing its listen
// address or TLS policy, rotating its token, or disabling the web console)
// without explicit confirmation. The write was
// NOT performed; the operator re-sends with ?confirm_admin=true to proceed. This
// guards against silently locking oneself out of the console with a single edit.
type adminGuardResponse struct {
	OK          bool     `json:"ok"`
	AdminChange bool     `json:"admin_change"`
	Message     string   `json:"message"`
	Changes     []string `json:"changes"`
}

// adminLockoutChanges reports the admin-reachability changes between the running
// config (prev) and a proposed one (next) that could lock an operator out of the
// console: disabling the admin interface, moving its listen address, rotating
// its token, changing its TLS/client-certificate policy, or disabling the web
// console. It returns one human-readable
// description per such change, or nil when none apply. Changes that only widen
// access (enabling admin or the console) are intentionally not flagged, and the
// guard is a no-op when admin is not currently serving.
func adminLockoutChanges(prev, next config.AdminConfig) []string {
	if !prev.Enabled {
		// Admin is not currently serving (this handler is only reachable when it
		// is, but guard defensively): there is no live session to lock out.
		return nil
	}
	if !next.Enabled {
		return []string{"the admin interface would be disabled"}
	}
	var changes []string
	if prev.Listen != next.Listen {
		changes = append(changes, fmt.Sprintf("the admin listen address would change from %q to %q", prev.Listen, next.Listen))
	}
	if prev.Token != next.Token {
		changes = append(changes, "the admin token would change (your current session would need to re-authenticate)")
	}
	if adminTLSReachabilityChanged(prev.TLS, next.TLS) {
		changes = append(changes, "the admin TLS or client-certificate policy would change (your current connection may need different trust or credentials)")
	}
	if prev.ConsoleEnabled() && !next.ConsoleEnabled() {
		changes = append(changes, "the web console would be disabled (only the basic config page would remain)")
	}
	return changes
}

func adminTLSReachabilityChanged(prev, next *config.AdminTLSConfig) bool {
	prevEnabled := prev != nil && prev.Enabled
	nextEnabled := next != nil && next.Enabled
	if prevEnabled != nextEnabled {
		return true
	}
	if !prevEnabled {
		return false
	}
	return !reflect.DeepEqual(prev, next)
}

// candidateRequiresAdminManage reports whether the proposed config change
// touches any setting under the [admin] subtree.
//
// Deprecated: use adminConfigEqual directly. This function is retained only
// for compatibility with tests that assert the old allow-list behavior; the
// Wave 1 object-level guard now treats any [admin] difference as requiring
// admin:manage.
func candidateRequiresAdminManage(cur, next *config.Config) bool {
	if cur == nil || next == nil {
		return false
	}
	return !adminConfigEqual(cur.Admin, next.Admin)
}

// rbacPrincipalsEqual reports whether two principal lists are equivalent
// regardless of order. It compares role, token, disabled flag, and expiry.
// A principal whose name appears in only one list makes the lists unequal.
func rbacPrincipalsEqual(a, b []config.AdminPrincipal) bool {
	if len(a) != len(b) {
		return false
	}
	byName := make(map[string]config.AdminPrincipal, len(a))
	for _, p := range a {
		byName[p.Name] = p
	}
	for _, p := range b {
		existing, ok := byName[p.Name]
		if !ok {
			return false
		}
		if existing.Role != p.Role ||
			rbac.TokenDigest(existing.Token) != rbac.TokenDigest(p.Token) ||
			existing.Disabled != p.Disabled ||
			!existing.ExpiresAt.Equal(p.ExpiresAt) {
			return false
		}
		// Compare the complete principal after normalizing fields already
		// compared semantically. New credential-policy fields must fail closed.
		existing.Token, p.Token = "", ""
		existing.ExpiresAt, p.ExpiresAt = time.Time{}, time.Time{}
		if !reflect.DeepEqual(existing, p) {
			return false
		}
	}
	return true
}

// rbacRolesEqual reports whether two role lists are equivalent regardless of
// order. It compares permission sets so a same-length role list cannot bypass
// the admin:manage guard by editing permissions.
func rbacRolesEqual(a, b []config.AdminRole) bool {
	if len(a) != len(b) {
		return false
	}
	byName := make(map[string]config.AdminRole, len(a))
	for _, r := range a {
		byName[r.Name] = r
	}
	for _, r := range b {
		existing, ok := byName[r.Name]
		if !ok {
			return false
		}
		if !stringSlicesEqualUnordered(existing.Permissions, r.Permissions) {
			return false
		}
		existing.Permissions, r.Permissions = nil, nil
		if !reflect.DeepEqual(existing, r) {
			return false
		}
	}
	return true
}

// stringSlicesEqualUnordered reports whether two string slices contain the
// same elements with the same multiplicities, ignoring order.
func stringSlicesEqualUnordered(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	count := make(map[string]int, len(a))
	for _, s := range a {
		count[s]++
	}
	for _, s := range b {
		count[s]--
		if count[s] < 0 {
			return false
		}
	}
	return true
}

// rbacIdentityFromRequest retrieves the rbac.Identity from the request context.
// Returns false when no identity is present (unauthenticated request or legacy
// caller that has not yet been migrated to the new stack).
func rbacIdentityFromRequest(r *http.Request) (rbac.Identity, bool) {
	return rbac.IdentityFromContext(r.Context())
}

// authorizeConfigCandidate enforces the authorization required to mutate the
// running configuration to next. It is the single chokepoint for the object-
// level guard (P3-02 / Wave 1):
//
//   - any configuration mutation requires config:apply;
//   - any change in the [admin] subtree additionally requires admin:manage.
//
// The function writes a 403 and returns false when the identity lacks a
// required permission. Callers must return immediately on false.
func (s *Server) authorizeConfigCandidate(w http.ResponseWriter, r *http.Request, action string, next *config.Config) bool {
	id, ok := rbacIdentityFromRequest(r)
	if ok && !id.Legacy && !id.Has(rbac.ConfigApply) {
		s.recordAudit(r, action, "config", "failure", "rejected: lacks config:apply")
		writeForbidden(w, r, rbac.ConfigApply, id)
		return false
	}
	if err := s.requireAdminManageForCandidate(r, action, next); err != nil {
		if authErr, ok := err.(*AuthorizationError); ok {
			writeJSON(w, authErr.Status, map[string]string{"error": authErr.Message})
			return false
		}
		writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
		return false
	}
	return true
}

// authorizeConfigTransition is the alias-safe form of authorizeConfigCandidate
// (C-01). It authorizes a mutation from an explicit immutable baseline to a
// candidate WITHOUT reloading the current configuration. Handlers that mutate
// a candidate derived from LoadConfig MUST use this form and pass a pristine,
// independent baseline: if LoadConfig returns a shared/cached pointer and the
// candidate is that same object mutated in place, a reload-based comparison
// would see current == candidate and silently skip the admin:manage guard.
// Callers must return immediately on false.
func (s *Server) authorizeConfigTransition(w http.ResponseWriter, r *http.Request, action string, current, next *config.Config) bool {
	id, ok := rbacIdentityFromRequest(r)
	if ok && !id.Legacy && !id.Has(rbac.ConfigApply) {
		s.recordAudit(r, action, "config", "failure", "rejected: lacks config:apply")
		writeForbidden(w, r, rbac.ConfigApply, id)
		return false
	}
	if !s.authorizeTrustTransition(w, r, action, current, next) {
		return false
	}
	if err := s.requireAdminManageAgainst(r, action, current, next); err != nil {
		if authErr, ok := err.(*AuthorizationError); ok {
			writeJSON(w, authErr.Status, map[string]string{"error": authErr.Message})
			return false
		}
		writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
		return false
	}
	return true
}

// authorizeTrustTransition requires config:trust for any change to a
// listener's trusted-proxy or inbound PROXY-protocol policy, whatever route
// produced the candidate.
//
// Gating the dedicated endpoint alone would be theatre: the same change is
// expressible through the generic structured patch surface, so the check is on
// the effective difference rather than on the operation name. Widening
// trusted_proxies lets the named range assert any client address to CIDR
// authentication, rate limiting, the WAF and the audit trail, so it is held to
// its own grant.
func (s *Server) authorizeTrustTransition(w http.ResponseWriter, r *http.Request, action string, current, next *config.Config) bool {
	if err := s.requireTrustAgainst(r, action, current, next); err != nil {
		id, _ := rbacIdentityFromRequest(r)
		writeForbidden(w, r, rbac.ConfigTrust, id)
		return false
	}
	return true
}

// requireTrustAgainst is shared by apply/patch and rollback. Rollback returns
// its authorization error to the caller because its handlers own the response.
func (s *Server) requireTrustAgainst(r *http.Request, action string, current, next *config.Config) error {
	if current == nil || next == nil || !clientAddressChanged(current, next) {
		return nil
	}
	id, ok := rbacIdentityFromRequest(r)
	if !ok || id.Legacy || id.Has(rbac.ConfigTrust) {
		return nil
	}
	s.recordAudit(r, action, "config", "failure", "rejected: lacks config:trust for a trusted-proxy change")
	return &AuthorizationError{Status: http.StatusForbidden, Message: "trusted-proxy change rejected: requires config:trust", Reason: "config_trust_required", Required: rbac.ConfigTrust}
}

// clientAddressChanged reports whether any listener's effective identity-trust
// policy differs between two configurations.
func clientAddressChanged(current, next *config.Config) bool {
	return !maps.Equal(clientAddressByListen(current), clientAddressByListen(next))
}

// clientAddressByListen renders each listen address's configured policy as a
// comparable string, including the inbound PROXY-protocol mode. That mode lets
// a trusted transport peer assert the client address even if forwarded_headers
// is empty. Addresses with no policy are absent rather than mapped to an empty
// value, so renaming or adding an untrusting listener is not mistaken for a
// trust change. Validation guarantees one policy per address, so the first
// block that declares one is authoritative.
func clientAddressByListen(c *config.Config) map[string]string {
	out := make(map[string]string, len(c.Servers))
	for i := range c.Servers {
		addr := strings.TrimSpace(c.Servers[i].Listen)
		if addr == "" || c.Servers[i].ClientAddress == nil {
			continue
		}
		if _, seen := out[addr]; seen {
			continue
		}
		out[addr] = clientAddressKey(c.Servers[i].ClientAddress) + "|proxy_protocol=" + strings.ToLower(strings.TrimSpace(c.Servers[i].ProxyProtocol))
	}
	return out
}

// requireAdminManageForCandidate enforces only the admin-subtree guard. It is
// used by write paths whose route-level permission is not config:apply (e.g.
// history:rollback) but whose candidate may still affect admin settings.
// P1-3: Refactored to return AuthorizationError instead of writing HTTP
// responses directly, preventing double-response bugs in rollback handlers.
func (s *Server) requireAdminManageForCandidate(r *http.Request, action string, next *config.Config) error {
	if s.deps.LoadConfig == nil || next == nil {
		s.recordAudit(r, action, "config", "failure", "rejected: cannot check admin change (LoadConfig unavailable)")
		return &AuthorizationError{Status: http.StatusServiceUnavailable, Message: "authorization check failed: system unavailable", Reason: "system_unavailable", Required: rbac.AdminManage}
	}
	cur, err := s.deps.LoadConfig()
	if err != nil || cur == nil {
		s.recordAudit(r, action, "config", "failure", "rejected: cannot load current config for admin change check")
		return &AuthorizationError{Status: http.StatusServiceUnavailable, Message: "authorization check failed: config unavailable", Reason: "config_unavailable", Required: rbac.AdminManage}
	}
	if adminConfigEqual(cur.Admin, next.Admin) {
		return nil
	}
	id, ok := rbacIdentityFromRequest(r)
	if !ok {
		s.recordAudit(r, action, "config", "failure", "rejected: admin change without identity")
		return &AuthorizationError{Status: http.StatusForbidden, Message: "admin change rejected", Reason: "admin_manage_required", Required: rbac.AdminManage}
	}
	if !id.Has(rbac.AdminManage) {
		s.recordAudit(r, action, "config", "failure", "rejected: admin change lacks admin:manage")
		return &AuthorizationError{Status: http.StatusForbidden, Message: "admin change rejected", Reason: "admin_manage_required", Required: rbac.AdminManage}
	}
	return nil
}

// requireAdminManageAgainst enforces the admin-subtree guard using an explicit
// immutable baseline instead of reloading the current configuration (C-01).
// current must be a pristine snapshot that the caller has NOT mutated, and next
// must be an independent candidate (e.g. a clone of current with the requested
// edits applied). This avoids the aliasing bypass where LoadConfig returns a
// shared pointer that a handler mutates in place: comparing current.Admin to
// next.Admin then always reports "equal" and the admin:manage guard is skipped.
func (s *Server) requireAdminManageAgainst(r *http.Request, action string, current, next *config.Config) error {
	if current == nil || next == nil {
		s.recordAudit(r, action, "config", "failure", "rejected: cannot check admin change (nil baseline or candidate)")
		return &AuthorizationError{Status: http.StatusServiceUnavailable, Message: "authorization check failed: system unavailable", Reason: "system_unavailable", Required: rbac.AdminManage}
	}
	if adminConfigEqual(current.Admin, next.Admin) {
		return nil
	}
	id, ok := rbacIdentityFromRequest(r)
	if !ok {
		s.recordAudit(r, action, "config", "failure", "rejected: admin change without identity")
		return &AuthorizationError{Status: http.StatusForbidden, Message: "admin change rejected", Reason: "admin_manage_required", Required: rbac.AdminManage}
	}
	if !id.Has(rbac.AdminManage) {
		s.recordAudit(r, action, "config", "failure", "rejected: admin change lacks admin:manage")
		return &AuthorizationError{Status: http.StatusForbidden, Message: "admin change rejected", Reason: "admin_manage_required", Required: rbac.AdminManage}
	}
	return nil
}

// authorizeRawCandidate parses body as a candidate config and runs the same
// object-level authorization as authorizeConfigCandidate. It returns the parsed
// config on success, or nil when it has already written an HTTP response.
func (s *Server) authorizeRawCandidate(w http.ResponseWriter, r *http.Request, action string, body []byte) *config.Config {
	next, err := config.Parse(body)
	if err != nil {
		// Caller will handle parse/validation errors.
		return nil
	}
	if !s.authorizeConfigCandidate(w, r, action, next) {
		return nil
	}
	return next
}

// adminConfigEqual reports whether two AdminConfig values are semantically
// equivalent for authorization purposes. Any difference in the [admin]
// subtree means the candidate requires admin:manage, regardless of whether
// the field is restart-required or hot-swappable.
func adminConfigEqual(a, b config.AdminConfig) bool {
	if rbac.TokenDigest(a.Token) != rbac.TokenDigest(b.Token) ||
		!adminRBACEqual(a.RBAC, b.RBAC) ||
		a.ConsoleEnabled() != b.ConsoleEnabled() ||
		pprofEnabled(a) != pprofEnabled(b) {
		return false
	}
	// Normalize only the established semantic equivalences, then compare the
	// entire subtree. Any new AdminConfig field automatically requires
	// admin:manage when it changes; a hand-maintained allow-list missed TLS and
	// pprof in the past. This is a conservative authorization check.
	a.Token, b.Token = "", ""
	a.RBAC, b.RBAC = config.AdminRBACConfig{}, config.AdminRBACConfig{}
	a.Console, b.Console = nil, nil
	a.PprofEnabled, b.PprofEnabled = nil, nil
	return reflect.DeepEqual(a, b)
}

// adminRBACEqual compares two AdminRBACConfig values, including role and
// principal contents.
func adminRBACEqual(a, b config.AdminRBACConfig) bool {
	if a.Enabled != b.Enabled || a.DefaultRole != b.DefaultRole {
		return false
	}
	if !rbacPrincipalsEqual(a.Principals, b.Principals) ||
		!rbacRolesEqual(a.Roles, b.Roles) {
		return false
	}
	a.Principals, b.Principals = nil, nil
	a.Roles, b.Roles = nil, nil
	return reflect.DeepEqual(a, b)
}
