// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"jul/internal/adminapi"
	"jul/internal/adminoidc"
	"jul/internal/cache"
	"jul/internal/config"
	"jul/internal/diagnose"
	"jul/internal/downloadbudget"
	"jul/internal/middleware"
	"jul/internal/observability"
	"jul/internal/rbac"
	"jul/internal/router"
	"jul/internal/server"
	"jul/internal/upstream"
)

// diagnoseBudget is the approved duration budget; tests shorten it.
var diagnoseBudget = diagnose.MaxDuration

// handleV1Diagnose explains one request against the serving snapshot and the
// access-log tail (#792), or answers a specialized native evidence question.
// Only an explicit, separately authorized TLS check can send traffic.
func (s *Server) handleV1Diagnose(w http.ResponseWriter, r *http.Request) {
	if !requireExternalMethod(w, r, http.MethodPost) {
		return
	}
	var req adminapi.DiagnoseRequest
	if _, e := readV1JSON(w, r, &req); e != nil {
		writeAPIError(w, r, adminapi.Errorf(e.Code, "Invalid diagnosis request body."))
		return
	}
	scope, msg := normalizeDiagnoseScope(req)
	if msg != "" {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeInvalidRequest, "%s", msg))
		return
	}
	if scope.Question == adminapi.DiagnosisQuestionDisk && !callerHas(r, rbac.DiagnoseDisk) {
		id, _ := rbac.IdentityFromContext(r.Context())
		writeForbidden(w, r, rbac.DiagnoseDisk, id)
		return
	}
	if scope.TLSCheck && !s.mayCheckClientTLS(r) {
		id, _ := rbac.IdentityFromContext(r.Context())
		writeForbidden(w, r, rbac.DiagnoseTLSCheck, id)
		return
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), diagnoseBudget)
	defer cancel()
	d, reads, err := s.diagnose(ctx, r, scope, req)
	if err != nil && r.Context().Err() != nil {
		// The caller went away: report what completed and draw no finding.
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeOperationFailed,
			"Diagnosis cancelled after %d completed evidence reads; no finding was produced.", reads))
		return
	}
	if err != nil && scope.Question == adminapi.DiagnosisQuestionReload {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeOperationFailed,
			"Reload diagnosis could not complete its bounded evidence reads."))
		return
	}
	if err != nil && scope.Question == adminapi.DiagnosisQuestionDisk {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeOperationFailed,
			"Disk diagnosis could not complete its bounded evidence reads."))
		return
	}
	d.Provenance.DurationMs = time.Since(start).Milliseconds()
	permission := s.askJulHandoffPermission(r)
	if adminapi.AllowsDiagnosisHandoff(scope.Question) &&
		(permission == "allowed" || (permission == "route" && scope.Question != adminapi.DiagnosisQuestionCache)) &&
		d.Code != adminapi.DiagnosisPermissionDenied {
		w.Header().Set(adminapi.DiagnosisAskJulHandoffHeader, "allowed")
	}
	writeAPIJSON(w, http.StatusOK, d)
}

func (s *Server) askJulHandoffPermission(r *http.Request) string {
	identity, ok := rbac.IdentityFromContext(r.Context())
	snapshot := s.requestAdminSnapshot(r)
	if snapshot.mode != authModeRBAC || snapshot != s.currentAuth() || !ok || identity.Legacy ||
		identity.Principal == "" || !hasExplicitAskUse(identity) || !identity.Has(rbac.StatusRead) ||
		!identity.Has(rbac.ObservabilityRead) {
		return ""
	}
	if identity.Has(rbac.CacheInspect) {
		return "allowed"
	}
	return "route"
}

func normalizeDiagnoseScope(req adminapi.DiagnoseRequest) (adminapi.DiagnosisScope, string) {
	sc := adminapi.DiagnosisScope{
		Method:         strings.ToUpper(strings.TrimSpace(req.Method)),
		Scheme:         strings.ToLower(strings.TrimSpace(req.Scheme)),
		Host:           strings.TrimSpace(req.Host),
		Path:           req.Path,
		Listen:         strings.TrimSpace(req.Listen),
		RequestID:      strings.TrimSpace(req.RequestID),
		IntendedTarget: strings.TrimSpace(req.IntendedTarget),
		Pool:           strings.TrimSpace(req.Pool),
		PoolScheme:     strings.ToLower(strings.TrimSpace(req.PoolScheme)),
		EventID:        strings.TrimSpace(req.EventID),
		TraceID:        strings.TrimSpace(req.TraceID),
		RouteID:        strings.TrimSpace(req.RouteID),
		WindowSec:      req.WindowSec,
	}
	question := strings.ToLower(strings.TrimSpace(req.Question))
	if req.PacingDirection != "" && question != adminapi.DiagnosisQuestionPacingPool {
		return sc, "pacing_direction applies to the pacing_pool question only"
	}
	if question == adminapi.DiagnosisQuestionPacingPool {
		scope := adminapi.DiagnosisScope{
			Question: question, Pool: sc.Pool, PacingDirection: strings.ToLower(strings.TrimSpace(req.PacingDirection)),
		}
		sc.Pool = ""
		if sc != (adminapi.DiagnosisScope{}) || req.SentUnder != nil || req.StreamRef != "" ||
			req.Transport != "" || req.Change != nil || req.WAFVerification != nil || req.SNI != "" ||
			req.TLSCheck || req.ApplyID != "" {
			return scope, "pacing_pool takes only pool, pacing_direction, and an optional target"
		}
		if !downloadbudget.ValidSubpoolName(scope.Pool) || (scope.PacingDirection != "download" && scope.PacingDirection != "upload") {
			return scope, "pacing_pool requires a named pool and pacing_direction of download or upload"
		}
		return scope, ""
	}
	if question == adminapi.DiagnosisQuestionGRPCStream || question == adminapi.DiagnosisQuestionStream {
		sc.Question = question
		return normalizeLongLivedScope(sc, req)
	}
	if req.StreamRef != "" || req.Transport != "" {
		return sc, "stream_ref and transport apply only to long-lived diagnosis"
	}
	if question != adminapi.DiagnosisQuestionChange && req.Change != nil {
		return sc, "change references apply to the change question only"
	}
	if question != adminapi.DiagnosisQuestionWAFVerify && req.WAFVerification != nil {
		return sc, "waf_verification applies to the waf_verify question only"
	}
	if question != adminapi.DiagnosisQuestionTLS && (req.SNI != "" || req.TLSCheck) {
		return sc, "sni and tls_check apply to the tls question only"
	}
	if question != adminapi.DiagnosisQuestionReload && question != adminapi.DiagnosisQuestionChange && strings.TrimSpace(req.ApplyID) != "" {
		return sc, "apply_id applies to the reload or change question"
	}
	if question != adminapi.DiagnosisQuestionBackendTLS && question != adminapi.DiagnosisQuestionTLS &&
		question != adminapi.DiagnosisQuestionTriage && question != adminapi.DiagnosisQuestionChange &&
		question != adminapi.DiagnosisQuestionAuth && sc.RouteID != "" {
		return sc, "route_id applies to the tls, backend_tls, triage, change, and auth questions only"
	}
	if question != adminapi.DiagnosisQuestionTriage && sc.WindowSec != 0 {
		return sc, "window_seconds applies to the triage question only"
	}
	switch q := question; q {
	case "", adminapi.DiagnosisQuestionRoute:
	case adminapi.DiagnosisQuestionCache:
		sc.Question = q
	case adminapi.DiagnosisQuestionTraffic:
		sc.Question = q
		if sc.RequestID == "" || sc.IntendedTarget != "" {
			return sc, "traffic diagnosis requires request_id and does not take intended_target"
		}
	case adminapi.DiagnosisQuestionLifecycle:
		sc.Question = q
		if sc.RequestID == "" || sc.IntendedTarget != "" {
			return sc, "lifecycle diagnosis requires request_id and does not take intended_target"
		}
	case adminapi.DiagnosisQuestionGRPC:
		sc.Question = q
		if sc.RequestID == "" || sc.IntendedTarget != "" {
			return sc, "grpc diagnosis requires request_id and does not take intended_target"
		}
	case adminapi.DiagnosisQuestionWAF:
		sc.Question = q
		return normalizeWAFDiagnosisScope(sc)
	case adminapi.DiagnosisQuestionWAFVerify:
		if sc != (adminapi.DiagnosisScope{}) || req.SentUnder != nil || req.WAFVerification == nil {
			return sc, "waf_verify takes only waf_verification references and an optional target"
		}
		sc.Question = q
		return sc, validateWAFVerification(*req.WAFVerification)
	case adminapi.DiagnosisQuestionReload:
		sc.Question = q
		sc.ApplyID = strings.TrimSpace(req.ApplyID)
		if sc.ApplyID == "" || len(sc.ApplyID) > 64 {
			return sc, "reload diagnosis requires an apply_id of at most 64 bytes"
		}
		if sc.Method != "" || sc.Scheme != "" || sc.Host != "" || sc.Path != "" ||
			sc.Listen != "" || sc.RequestID != "" || sc.IntendedTarget != "" ||
			sc.Pool != "" || sc.PoolScheme != "" || sc.EventID != "" || sc.TraceID != "" ||
			req.SentUnder != nil {
			return sc, "reload diagnosis accepts only apply_id and an optional target"
		}
		return sc, ""
	case adminapi.DiagnosisQuestionDisk:
		sc.Question = q
		if sc.RequestID != "" || sc.IntendedTarget != "" || sc.Pool != "" || sc.PoolScheme != "" ||
			sc.EventID != "" || sc.TraceID != "" || req.SentUnder != nil || strings.TrimSpace(req.ApplyID) != "" {
			return sc, "disk diagnosis accepts only a route request and an optional target"
		}
	case adminapi.DiagnosisQuestionChange:
		sc.Question = q
		sc.ApplyID = strings.TrimSpace(req.ApplyID)
		if reason := validateChangeReferences(&sc, req); reason != "" {
			return sc, reason
		}
	case adminapi.DiagnosisQuestionTLS:
		sc.Question = q
		return normalizeTLSDiagnosisScope(sc, req)
	case adminapi.DiagnosisQuestionBackendTLS:
		sc.Question = q
		return normalizeBackendTLSDiagnosisScope(sc, req)
	case adminapi.DiagnosisQuestionTriage:
		sc.Question = q
		return normalizeTriageScope(sc, req)
	case adminapi.DiagnosisQuestionAuth:
		sc.Question = q
		return normalizeAuthDiagnosisScope(sc, req)
	case adminapi.DiagnosisQuestionPressure, adminapi.DiagnosisQuestionAdmission:
		sc.Question = q
		return normalizePressureScope(sc, req)
	case adminapi.DiagnosisQuestionDiscovery:
		sc.Question = q
		return normalizeDiscoveryScope(sc, req)
	case adminapi.DiagnosisQuestionHTTP3:
		sc.Question = q
		return normalizeHTTP3DiagnosisScope(sc, req)
	case adminapi.DiagnosisQuestionUpstream:
		sc.Question = q
		if sc.EventID != "" || sc.TraceID != "" {
			return sc, "event_id and trace_id apply to the waf question only"
		}
		if !validDiagnosisPool(sc.Pool) {
			return sc, "pool must be a safe upstream name of at most 128 bytes"
		}
		if sc.PoolScheme == "" {
			sc.PoolScheme = "http"
		}
		if sc.PoolScheme != "http" && sc.PoolScheme != "https" {
			return sc, "pool_scheme must be http or https"
		}
		if sc.IntendedTarget != "" {
			return sc, "intended_target applies to the route question only"
		}
		if sc.RequestID == "" {
			if sc.Method != "" || sc.Scheme != "" || sc.Host != "" || sc.Path != "" || sc.Listen != "" {
				return sc, "route fields require request_id for an upstream diagnosis"
			}
			return sc, ""
		}
	default:
		return sc, "question must be route, cache, upstream, traffic, pacing_pool, waf, waf_verify, reload, disk, tls, backend_tls, grpc, grpc_stream, stream, triage, lifecycle, change, auth, pressure, admission, discovery or http3"
	}
	if sc.EventID != "" || sc.TraceID != "" {
		return sc, "event_id and trace_id apply to the waf question only"
	}
	if sc.Question != adminapi.DiagnosisQuestionUpstream && (sc.Pool != "" || sc.PoolScheme != "") {
		return sc, "pool and pool_scheme apply to the upstream question only"
	}
	if sc.Method == "" {
		sc.Method = http.MethodGet
	}
	if sc.Scheme == "" {
		sc.Scheme = "http"
	}
	switch {
	case len(sc.Method) > 16 || strings.Trim(sc.Method, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "":
		return sc, "method must be an HTTP method name of at most 16 letters"
	case sc.Scheme != "http" && sc.Scheme != "https":
		return sc, "scheme must be http or https"
	case sc.Host == "" || len(sc.Host) > 261 || strings.ContainsAny(sc.Host, " \t\r\n/"):
		return sc, "host is required and must be a host name with an optional port"
	case !strings.HasPrefix(sc.Path, "/") || len(sc.Path) > 2048 || strings.ContainsAny(sc.Path, "?# \t\r\n"):
		return sc, "path is required, must start with / and must not include a query or fragment"
	case sc.RequestID != "" && !middleware.ValidRequestID(sc.RequestID):
		return sc, "request_id must be a token of at most 128 bytes, as Jul keeps in X-Request-ID"
	case len(sc.Listen) > 261 || len(sc.IntendedTarget) > 2048:
		return sc, "listen or intended_target is too long"
	case sc.Question == adminapi.DiagnosisQuestionCache && sc.IntendedTarget != "":
		return sc, "intended_target applies to the route question only"
	}
	return sc, ""
}

// diagnose gathers the bounded evidence and classifies it. The error is
// non-nil only when the caller cancelled; reads counts the reads that
// completed.
//
// The reads run in a worker so the duration budget holds even while one is in
// progress: at the deadline the handler answers with what completed and
// abandons the rest. The worker keeps the principal's slot until it finishes,
// so an abandoned read still counts against the one-diagnosis limit.
func (s *Server) diagnose(ctx context.Context, r *http.Request, scope adminapi.DiagnosisScope, req adminapi.DiagnoseRequest) (adminapi.Diagnosis, int, error) {
	if scope.Question == adminapi.DiagnosisQuestionGRPCStream || scope.Question == adminapi.DiagnosisQuestionStream {
		var pin func() func()
		return s.diagnoseNativeObservation(ctx, r, scope, req, func(ctx context.Context, live server.LiveSnapshot, d adminapi.Diagnosis, authorized func() bool) adminapi.Diagnosis {
			return s.readLongLivedDiagnosis(ctx, live, d, authorized, &pin)
		}, &pin)
	}
	if scope.Question == adminapi.DiagnosisQuestionWAFVerify {
		return s.diagnoseNativeObservation(ctx, r, scope, req, func(ctx context.Context, live server.LiveSnapshot, d adminapi.Diagnosis, authorized func() bool) adminapi.Diagnosis {
			return s.readWAFVerification(ctx, r, live, d, *req.WAFVerification, authorized)
		})
	}
	if scope.Question == adminapi.DiagnosisQuestionChange {
		return s.diagnoseNativeObservation(ctx, r, scope, req, func(ctx context.Context, live server.LiveSnapshot, d adminapi.Diagnosis, authorized func() bool) adminapi.Diagnosis {
			return s.readChangeDiagnosis(ctx, r, live, d, req, authorized)
		})
	}
	if scope.Question == adminapi.DiagnosisQuestionLifecycle {
		return s.diagnoseNativeObservation(ctx, r, scope, req, func(ctx context.Context, live server.LiveSnapshot, d adminapi.Diagnosis, authorized func() bool) adminapi.Diagnosis {
			return s.readLifecycleDiagnosis(ctx, r, live, d, authorized)
		})
	}
	if scope.Question == adminapi.DiagnosisQuestionTriage {
		readTraffic := callerHas(r, rbac.ObservabilityRead)
		return s.diagnoseNativeObservation(ctx, r, scope, req, func(ctx context.Context, live server.LiveSnapshot, d adminapi.Diagnosis, authorized func() bool) adminapi.Diagnosis {
			return s.readTriage(ctx, live, d, authorized, readTraffic)
		})
	}
	if scope.Question == adminapi.DiagnosisQuestionAuth {
		return s.diagnoseNativeObservation(ctx, r, scope, req, s.readAuthDiagnosis)
	}
	if scope.Question == adminapi.DiagnosisQuestionPressure {
		return s.diagnoseNativeObservation(ctx, r, scope, req, s.readPressure)
	}
	if scope.Question == adminapi.DiagnosisQuestionAdmission {
		return s.diagnoseNativeObservation(ctx, r, scope, req, s.readAdmission)
	}
	if scope.Question == adminapi.DiagnosisQuestionDiscovery {
		return s.diagnoseNativeObservation(ctx, r, scope, req, s.readDiscoveryDiagnosis)
	}
	if scope.Question == adminapi.DiagnosisQuestionHTTP3 {
		return s.diagnoseNativeObservation(ctx, r, scope, req, s.readHTTP3Diagnosis)
	}
	if scope.Question == adminapi.DiagnosisQuestionUpstream {
		return s.diagnoseUpstream(ctx, r, scope, req)
	}
	if scope.Question == adminapi.DiagnosisQuestionTraffic {
		return s.diagnoseNativeObservation(ctx, r, scope, req, s.readTrafficDiagnosis)
	}
	if scope.Question == adminapi.DiagnosisQuestionPacingPool {
		return s.diagnoseNativeObservation(ctx, r, scope, req, s.readPacingPoolDiagnosis)
	}
	if scope.Question == adminapi.DiagnosisQuestionWAF {
		return s.diagnoseNativeObservation(ctx, r, scope, req, s.readWAFDiagnosis)
	}
	if scope.Question == adminapi.DiagnosisQuestionReload {
		return s.diagnoseReload(ctx, r, scope, req)
	}
	if scope.Question == adminapi.DiagnosisQuestionDisk {
		return s.diagnoseDisk(ctx, r, scope, req)
	}
	if scope.Question == adminapi.DiagnosisQuestionTLS {
		mayCheck := s.mayCheckClientTLS(r)
		mayReadHistory := callerHas(r, rbac.ObservabilityRead)
		return s.diagnoseNativeObservation(ctx, r, scope, req, func(ctx context.Context, live server.LiveSnapshot, d adminapi.Diagnosis, authorized func() bool) adminapi.Diagnosis {
			return s.readTLSDiagnosis(ctx, live, d, authorized, mayCheck, mayReadHistory)
		})
	}
	if scope.Question == adminapi.DiagnosisQuestionBackendTLS {
		mayObserve, mayReadNames := callerHas(r, rbac.ObservabilityRead), callerHas(r, rbac.ConfigRead)
		return s.diagnoseNativeObservation(ctx, r, scope, req, func(ctx context.Context, live server.LiveSnapshot, d adminapi.Diagnosis, authorized func() bool) adminapi.Diagnosis {
			return s.readBackendTLSDiagnosis(ctx, live, d, authorized, mayObserve, mayReadNames)
		})
	}
	live := s.liveSnapshot()
	in := diagnose.Input{
		Scope:       scope,
		Target:      s.diagnosisTarget(live),
		ActivatedAt: live.ActivatedAt,
		SentUnder:   req.SentUnder,
		Expected:    req.Target,
		Now:         time.Now(),
		Provenance:  adminapi.DiagnosisProvenance{Build: s.deps.Version},
		GRPCEnabled: s.buildCapabilities().GRPC,
	}
	if scope.Question == adminapi.DiagnosisQuestionGRPC && !in.GRPCEnabled {
		return diagnose.Diagnose(in), 0, nil
	}
	// The router canonicalizes the path in place before the access log
	// records it, so a record of /app//page reads /app/page.
	keyScope := scope
	keyScope.Path = router.CanonicalPath(scope.Path)
	in.Key = diagnoseKey(keyScope)
	if scope.Question == adminapi.DiagnosisQuestionCache && keyScope.Path != scope.Path {
		in.RoutedPath = keyScope.Path
	}
	if scope.Question == adminapi.DiagnosisQuestionCache {
		in.CacheInspect = inspectionHost(scope.Host, live.EffectiveConfig)
	}
	if diagnose.TargetMismatch(req.Target, in.Target) {
		return diagnose.Diagnose(in), 0, nil
	}

	principal := s.callerPrincipal(r)
	if _, busy := s.diagnoses.LoadOrStore(principal, struct{}{}); busy {
		in.Simulation.Problem = "not run: another diagnosis by this principal is in progress."
		in.Observation = diagnose.Observation{State: diagnose.ObservationLimit, Limit: "concurrency"}
		return diagnose.Diagnose(in), 0, nil
	}

	type simulated struct {
		sim       diagnose.Simulation
		listeners []string
	}
	simc := make(chan simulated, 1)
	type observed struct {
		obs   diagnose.Observation
		cache diagnose.CacheInput
		read  bool
	}
	obsc := make(chan observed, 1)
	evidence := requestEvidenceAccess(r, scope.RequestID, live.EffectiveConfig, s.deps.RecentLogs != nil)
	cacheAccess := diagnose.CacheNotRead
	cacheDetail := ""
	authBefore := s.requestAdminSnapshot(r)
	if scope.Question == adminapi.DiagnosisQuestionCache {
		cacheAccess, cacheDetail = s.cacheDecisionAccess(r)
	}
	go func() {
		sim, listeners := s.simulateServing(live, scope)
		simc <- simulated{sim, listeners}
		var o observed
		if ctx.Err() == nil {
			o.obs = s.observeTail(ctx, evidence, scope.RequestID)
		}
		if scope.Question == adminapi.DiagnosisQuestionCache && ctx.Err() == nil {
			o.cache, o.read = s.observeCache(ctx, live.EffectiveConfig, sim, scope, cacheAccess, cacheDetail)
		}
		// Release before delivering, so the principal's next diagnosis,
		// sent once this one answers, never sees its own slot still held.
		s.diagnoses.Delete(principal)
		obsc <- o
	}()

	reads := 0
	select {
	case got := <-simc:
		in.Simulation, in.HostListeners = got.sim, got.listeners
		if got.sim.ServesSentPath {
			in.Key, in.RoutedPath = diagnoseKey(scope), ""
		}
		reads++
	case <-ctx.Done():
	}
	if ctx.Err() != nil {
		return s.diagnoseStopped(ctx, in, reads)
	}
	in.FreshRequestID = freshRequestID()
	select {
	case o := <-obsc:
		in.Observation, in.Cache = o.obs, o.cache
		if in.Observation.State == diagnose.ObservationRead {
			reads++
		}
		if o.read {
			reads++
			s.confirmCacheDecisions(r, authBefore, &in.Cache)
		}
	case <-ctx.Done():
	}
	if ctx.Err() != nil {
		return s.diagnoseStopped(ctx, in, reads)
	}
	after := s.liveSnapshot()
	in.TargetChanged = after.Generation != live.Generation || s.servingVersionOf(after) != in.Target.ServingVersion ||
		after.ActivationID != live.ActivationID
	if scope.Question == adminapi.DiagnosisQuestionCache && authBefore != s.currentAuth() && in.Observation.State == diagnose.ObservationRead {
		in.Observation = diagnose.Observation{State: diagnose.ObservationDenied}
	}
	if scope.Question == adminapi.DiagnosisQuestionCache &&
		authBefore == s.currentAuth() && callerHas(r, rbac.CachePurge) {
		in.CanPreviewCachePurge = func(sel adminapi.CacheSelector) bool {
			norm, err := cache.ParseSelector(toCacheSelector(sel), live.EffectiveConfig)
			return err == nil && !norm.BroadScope
		}
	}
	in.Provenance.EvidenceReads = reads
	result := diagnose.Diagnose(in)
	if offered := result.CacheTool; offered != nil {
		if si, _, bound := proposalRouteIndex(live.EffectiveConfig, offered.RouteID); !bound ||
			live.EffectiveConfig.Servers[si].Listen != in.Simulation.ServingListen || !s.verifyLiveCacheReview(r) {
			result.CacheTool = nil
		} else {
			offered.TagIngestionEnabled = len(live.EffectiveConfig.Cache.TagHeaders) != 0
		}
	}
	if review := result.CachePurge; review != nil {
		target := s.cachePurgeTarget(live)
		norm, err := cache.ParseSelector(toCacheSelector(review.Selector), live.EffectiveConfig)
		if target == "" || err != nil {
			result.CachePurge = nil
		} else {
			review.Token = s.mintPreviewToken(s.callerPrincipal(r), "diagnosis:"+target+":"+norm.DigestHex(), false, 0, time.Now())
		}
	}
	return result, reads, nil
}

// startDiagnosisWorker returns nil when the principal already has a worker.
// The worker, not the waiting request, releases the slot before delivering
// the result, even if the request has timed out.
func startDiagnosisWorker[T any](s *Server, r *http.Request, read func() T) <-chan T {
	principal := s.callerPrincipal(r)
	if _, busy := s.diagnoses.LoadOrStore(principal, struct{}{}); busy {
		return nil
	}
	ready := make(chan T, 1)
	go func() {
		result := read()
		s.diagnoses.Delete(principal)
		ready <- result
	}()
	return ready
}

func (s *Server) diagnoseReload(
	ctx context.Context,
	r *http.Request,
	scope adminapi.DiagnosisScope,
	req adminapi.DiagnoseRequest,
) (adminapi.Diagnosis, int, error) {
	var completed atomic.Int32
	stopped := func() (adminapi.Diagnosis, int, error) {
		reads := int(completed.Load())
		if errors.Is(ctx.Err(), context.Canceled) {
			return adminapi.Diagnosis{}, reads, ctx.Err()
		}
		return diagnose.DiagnoseReload(diagnose.ReloadInput{
			Scope: scope, Now: time.Now(), Reference: diagnose.ReloadReferenceLimitReached, EvidenceReads: reads,
		}), reads, nil
	}
	if ctx.Err() != nil {
		return stopped()
	}
	type result struct {
		diagnosis adminapi.Diagnosis
		reads     int
		err       error
	}
	ready := startDiagnosisWorker(s, r, func() result {
		d, reads, err := s.diagnoseReloadRead(ctx, r, scope, req, &completed)
		return result{d, reads, err}
	})
	if ready == nil {
		d, reads, err := stopped()
		d.Summary = "Another diagnosis by this principal is in progress."
		return d, reads, err
	}
	select {
	case got := <-ready:
		if ctx.Err() != nil {
			return stopped()
		}
		return got.diagnosis, got.reads, got.err
	case <-ctx.Done():
		return stopped()
	}
}

func (s *Server) diagnoseReloadRead(
	ctx context.Context,
	r *http.Request,
	scope adminapi.DiagnosisScope,
	req adminapi.DiagnoseRequest,
	completed *atomic.Int32,
) (adminapi.Diagnosis, int, error) {
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.Canceled) {
			return adminapi.Diagnosis{}, 0, err
		}
		return diagnose.DiagnoseReload(diagnose.ReloadInput{
			Scope: scope, Now: time.Now(), Reference: diagnose.ReloadReferenceLimitReached,
		}), 0, nil
	}
	auth := s.requestAdminSnapshot(r)
	live := s.liveSnapshot()
	target := s.diagnosisTarget(live)
	in := diagnose.ReloadInput{
		Scope: scope, Target: target, Activated: live.ActivatedAt, Now: time.Now(),
		EvidenceReads: 1, CurrentActivation: live.ActivationID,
	}
	completed.Store(int32(in.EvidenceReads))
	var projectionErr error
	if !callerHas(r, rbac.StatusRead) || auth != s.currentAuth() {
		in.Reference = diagnose.ReloadReferenceDenied
	} else if err := ctx.Err(); errors.Is(err, context.Canceled) {
		return adminapi.Diagnosis{}, in.EvidenceReads, err
	} else if errors.Is(err, context.DeadlineExceeded) {
		in.Reference = diagnose.ReloadReferenceLimitReached
	} else {
		authority := s.currentAuthority()
		in.Authority = authority.Mode
		in.AuthoritySource = authority.Source
		in.AuthorityState = authority.ConfigState
		if diagnose.TargetMismatch(req.Target, target) {
			in.Reference = diagnose.ReloadReferenceTargetMismatch
		} else if strings.HasPrefix(scope.ApplyID, preflightReferencePrefix) {
			in.EvidenceReads++
			completed.Store(int32(in.EvidenceReads))
			in.Receipt = s.readPreflightDiagnosis(r, scope.ApplyID, in.Now)
			if in.Receipt == nil {
				in.Reference = diagnose.ReloadReferenceUnavailable
			} else {
				in.Receipt.CurrentAuthority = in.Authority
				in.Receipt.AuthoritySource = in.AuthoritySource
				in.Receipt.AuthorityState = in.AuthorityState
				in.Reference, in.RecordsRead = diagnose.ReloadReferenceFound, 1
				raw, err := json.Marshal(in.Receipt)
				projectionErr, in.BytesRead = err, len(raw)
			}
		} else {
			parsedID, parseErr := parseManagedApplyID(scope.ApplyID)
			switch {
			case parseErr != nil:
				in.Reference = diagnose.ReloadReferenceMalformed
			case parsedID.Instance != "" && parsedID.Instance != s.bootID():
				in.Reference = diagnose.ReloadReferenceDifferentBoot
			case s.deps.ManagedApplies == nil:
				in.Reference = diagnose.ReloadReferenceUnavailable
				in.EvidenceReads++
				completed.Store(int32(in.EvidenceReads))
			default:
				if err := ctx.Err(); errors.Is(err, context.Canceled) {
					return adminapi.Diagnosis{}, in.EvidenceReads, err
				} else if errors.Is(err, context.DeadlineExceeded) {
					in.Reference = diagnose.ReloadReferenceLimitReached
					break
				}
				in.EvidenceReads++
				record, found := s.deps.ManagedApplies.Get(scope.ApplyID)
				completed.Store(int32(in.EvidenceReads))
				if !found {
					in.Reference = diagnose.ReloadReferenceUnavailable
					break
				}
				in.RecordsRead = 1
				in.Reference = diagnose.ReloadReferenceFound
				if record.Result.Reload != nil {
					in.PublicationActivation = record.Result.Reload.PublicationActivation
				}
				if record.Result.PendingRestart != nil &&
					record.Result.PendingRestart.State == "managed_staged" {
					in.StagedCandidateVersion = record.Result.PendingRestart.StagedVersion
				}
				pending := s.pendingRestartState()
				if s.deps.PendingRestart != nil {
					in.EvidenceReads++
					completed.Store(int32(in.EvidenceReads))
				}
				in.Receipt = diagnosisReloadReceipt(record, pending)
				in.Receipt.ReceiptAvailable = true
				in.Receipt.CurrentAuthority = in.Authority
				in.Receipt.AuthoritySource = in.AuthoritySource
				in.Receipt.AuthorityState = in.AuthorityState
				raw, err := json.Marshal(in.Receipt)
				if err != nil {
					projectionErr = err
				} else {
					in.BytesRead = len(raw)
				}
			}
		}
	}
	if err := ctx.Err(); errors.Is(err, context.Canceled) {
		return adminapi.Diagnosis{}, in.EvidenceReads, err
	}
	after := s.liveSnapshot()
	afterTarget := s.diagnosisTarget(after)
	if auth != s.currentAuth() {
		in.Reference = diagnose.ReloadReferenceDenied
		in.Receipt = nil
	} else if afterTarget != target || after.ActivationID != live.ActivationID || !after.ActivatedAt.Equal(live.ActivatedAt) {
		in.Reference = diagnose.ReloadReferenceTargetChanged
		in.Receipt = nil
		in.Target = afterTarget
		in.Activated = after.ActivatedAt
		in.CurrentActivation = after.ActivationID
	} else {
		authorityAfter := s.currentAuthority()
		if in.Authority != "" && (authorityAfter.Mode != in.Authority ||
			authorityAfter.Source != in.AuthoritySource || authorityAfter.ConfigState != in.AuthorityState) {
			in.Reference = diagnose.ReloadReferenceTargetChanged
			in.Receipt = nil
		} else {
			in.Target = afterTarget
		}
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return adminapi.Diagnosis{}, in.EvidenceReads, ctx.Err()
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) &&
		in.Reference != diagnose.ReloadReferenceDenied &&
		in.Reference != diagnose.ReloadReferenceTargetChanged {
		in.Reference = diagnose.ReloadReferenceLimitReached
		in.Receipt = nil
	}
	if projectionErr != nil {
		return adminapi.Diagnosis{}, in.EvidenceReads, projectionErr
	}
	return diagnose.DiagnoseReload(in), in.EvidenceReads, nil
}

func diagnosisReloadReceipt(record ManagedApplyRecord, pending adminapi.PendingRestartState) *adminapi.DiagnosisReload {
	result := record.Result
	receipt := &adminapi.DiagnosisReload{
		ApplyID:          record.ID,
		State:            string(record.State),
		Operation:        string(record.Operation),
		Mode:             result.Mode,
		Terminal:         record.State == ManagedApplyTerminal,
		StartedAt:        adminapi.Timestamp(record.StartedAt),
		Deadline:         adminapi.Timestamp(record.Deadline),
		CompletedAt:      adminapi.Timestamp(record.CompletedAt),
		Persisted:        result.Persisted,
		PersistedVersion: result.FinalDiskVersion,
		DesiredVersion:   result.DesiredVersion,
		ServingVersion:   result.ServingVersion,
	}
	if receipt.PersistedVersion == "" {
		receipt.PersistedVersion = result.PersistedVersion
	}
	if result.Reload != nil {
		reload := result.Reload
		receipt.Outcome = adminapi.ReloadOutcome(reload.Outcome)
		receipt.Published = reload.Published
		receipt.PublicationActivation = reload.PublicationActivation
		receipt.Persisted = receipt.Persisted || reload.Persisted
		if reload.ServingVersion != "" {
			receipt.ServingVersion = reload.ServingVersion
		}
		if receipt.DesiredVersion == "" {
			receipt.DesiredVersion = reload.DesiredVersion
		}
		if receipt.StartedAt == "" && !reload.StartedAt.IsZero() {
			receipt.StartedAt = adminapi.Timestamp(reload.StartedAt)
		}
		if receipt.CompletedAt == "" && !reload.CompletedAt.IsZero() {
			receipt.CompletedAt = adminapi.Timestamp(reload.CompletedAt)
		}
		receipt.TimedOut = reload.TimedOut
		receipt.TimedOutPhase = reload.TimedOutPhase
		receipt.FailedPhase = reload.FailedPhase
		receipt.HTTP = diagnosisReloadPhase(reload.HTTP)
		receipt.Stream = diagnosisReloadPhase(reload.Stream)
		receipt.Admin = diagnosisReloadPhase(reload.Admin)
		if p := reload.PluginFailure; p != nil && receipt.Terminal && !reload.Published {
			receipt.PluginFailure = &adminapi.DiagnosisPluginFailure{
				Plugin: p.Plugin, ABI: p.ABI, Digest: p.Digest, Outcome: p.Outcome,
			}
		}
	}
	if result.AppOutcome != "" {
		receipt.Outcome = adminapi.ReloadOutcome(result.AppOutcome)
	}
	if receipt.Outcome == "" && result.OK && result.PendingRestart != nil && result.PendingRestart.State == "managed_staged" {
		receipt.Outcome = adminapi.OutcomeStaged
	}
	if pending.Pending {
		receipt.PendingRestart = &adminapi.DiagnosisPendingStage{
			State:             pending.State,
			StagedAt:          pending.StagedAt,
			StagedVersion:     pending.StagedVersion,
			VersionComparison: pending.VersionComparison,
			Subsystems:        append([]string(nil), pending.Subsystems...),
		}
	}
	return receipt
}

func diagnosisReloadPhase(in server.ReloadSubsystemResult) *adminapi.DiagnosisReloadPhase {
	if in.Status == "" {
		return nil
	}
	return &adminapi.DiagnosisReloadPhase{Status: string(in.Status), DurationMS: in.DurationMS}
}

// diagnoseKey is the request as the tail records it, and why that form cannot
// tell it apart from other requests when it cannot. The tail redacts path
// segments and strips the port with a helper that also truncates IPv6
// literals, so equality on a lossy form is not a correlation.
func diagnoseKey(scope adminapi.DiagnosisScope) diagnose.Key {
	k := diagnose.Key{Method: scope.Method}
	k.Host, k.Path = observability.TailForm(scope.Host, scope.Path)
	host := scope.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	} else {
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	}
	switch {
	case k.Path != scope.Path:
		k.Inexact = "the tail records the path as " + k.Path + ", a redacted or shortened form that other paths share"
	case !strings.EqualFold(k.Host, host):
		k.Inexact = "the tail records the host as " + k.Host + ", a form that other hosts share"
	}
	return k
}

// diagnoseStopped turns an ended context into the duration budget, or into
// an error when the caller cancelled.
func (s *Server) diagnoseStopped(ctx context.Context, in diagnose.Input, reads int) (adminapi.Diagnosis, int, error) {
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return adminapi.Diagnosis{}, reads, ctx.Err()
	}
	in.Observation = diagnose.Observation{State: diagnose.ObservationLimit, Limit: "duration"}
	in.Provenance.EvidenceReads = reads
	return diagnose.Diagnose(in), reads, nil
}

func (s *Server) diagnosisTarget(live server.LiveSnapshot) adminapi.DiagnosisTarget {
	return adminapi.DiagnosisTarget{Kind: "serving", ServingVersion: s.servingVersionOf(live), BootID: s.bootID(), Generation: live.Generation}
}

// requestEvidenceAccess decides, before any read, whether request evidence may be read:
// it returns the observation to report instead, or ObservationRead when the
// read may proceed. It runs on the handler goroutine, which owns r.
func requestEvidenceAccess(r *http.Request, id string, cfg *config.Config, hasReader bool) diagnose.ObservationState {
	switch {
	case id == "":
		return diagnose.ObservationNotRequested
	case !callerHas(r, rbac.ObservabilityRead):
		return diagnose.ObservationDenied
	case cfg != nil && !cfg.Observability.AccessLog.IsEnabled():
		return diagnose.ObservationDisabled
	case !hasReader:
		return diagnose.ObservationUnreadable
	}
	return diagnose.ObservationRead
}

// observeTail reads at most diagnose.MaxRecords tail entries and
// diagnose.MaxBytes of their serialized form and internal correlation fields,
// keeping those that carry id.
func (s *Server) observeTail(ctx context.Context, access diagnose.ObservationState, id string) diagnose.Observation {
	if access != diagnose.ObservationRead {
		return diagnose.Observation{State: access}
	}
	var matches []diagnose.Record
	obs := s.scanDiagnosisTail(ctx, func(e observability.LogEntry) {
		if e.RequestID == id {
			matches = append(matches, diagnosisLogRecord(e))
		}
	})
	if obs.State == diagnose.ObservationRead {
		obs.Matches = matches
	}
	return obs
}

func (s *Server) scanDiagnosisTail(ctx context.Context, visit func(observability.LogEntry)) diagnose.Observation {
	entries := s.deps.RecentLogs(diagnose.MaxRecords)
	if len(entries) > diagnose.MaxRecords {
		return diagnose.Observation{State: diagnose.ObservationLimit, Limit: "records"}
	}
	obs := diagnose.Observation{State: diagnose.ObservationRead, Full: len(entries) >= diagnose.MaxRecords}
	bytes := 0
	for i, e := range entries {
		if i%64 == 0 && ctx.Err() != nil {
			return diagnose.Observation{State: diagnose.ObservationLimit, Limit: "duration", Records: i, Bytes: bytes}
		}
		raw, err := json.Marshal(e)
		if err != nil {
			return diagnose.Observation{State: diagnose.ObservationUnreadable}
		}
		size := diagnosisLogBytes(e, raw)
		if size > diagnose.MaxBytes-bytes {
			return diagnose.Observation{State: diagnose.ObservationLimit, Limit: "bytes", Records: i, Bytes: bytes}
		}
		bytes += size
		visit(e)
	}
	obs.Records, obs.Bytes = len(entries), bytes
	return obs
}

func diagnosisLogBytes(e observability.LogEntry, raw []byte) int {
	// These fields are intentionally excluded from the public log JSON.
	cacheBytes := 0
	if e.CacheExchange != 0 {
		cacheBytes = 8
	}
	routeBytes := 0
	if e.Route.Recorded {
		routeBytes = 2*8 + 1
	}
	return len(raw) + len(e.ClientPath) + len(e.ServingListener) + len(e.RouteID) + 5 + e.RateDecision.EvidenceBytes() +
		len(e.PacingDirection) + len(e.PacingTier) + len(e.PacingPool) +
		len(e.TrafficControl) + len(e.TrafficReason) +
		len(e.GRPC.Mode) + len(e.GRPC.Outcome) + len(e.GRPC.RPC) + len(e.GRPC.Descriptor) + len(e.GRPC.Status) + len(e.GRPC.Backend) +
		e.Plugin.EvidenceBytes() + len(e.WAFEventID) + cacheBytes + routeBytes
}

func diagnosisLogRecord(e observability.LogEntry) diagnose.Record {
	rec := diagnose.Record{
		Time: e.Time, Method: e.Method, Host: e.Host, Path: e.Path,
		Status: e.Status, UpstreamReason: e.UpstreamReason,
		Generation: e.Generation, AttemptsTotal: e.AttemptsTotal,
		AttemptsTruncated: e.AttemptsTruncated, Responder: e.Responder, RouteID: e.RouteID,
		Route:                e.Route,
		UpstreamNotAttempted: e.UpstreamNotAttempted,
		GRPC:                 e.GRPC,
		Plugin:               e.Plugin,
		ClientPath:           e.ClientPath,
		Traffic:              e.Traffic, RateDecision: e.RateDecision, PacingReason: e.PacingReason,
		PacingDirection: e.PacingDirection, PacingTier: e.PacingTier, PacingPool: e.PacingPool,
		DownloadDeliveryRefusal: e.DownloadDeliveryRefusal,
		Listen:                  e.ServingListener, TLS: e.TLS,
		CacheExchange: e.CacheExchange,
		WAFEventID:    e.WAFEventID,
	}
	for _, at := range e.Attempts {
		rec.Attempts = append(rec.Attempts, adminapi.DiagnosisAttempt{
			N: at.N, Backend: at.Backend, Outcome: at.Outcome, Status: at.Status, TLSFailure: at.TLSFailure,
		})
	}
	return rec
}

// callerHas reports whether the request's principal holds perm. A caller
// with no RBAC identity authenticated through the legacy shared token, which
// already passed the route's own gate and holds every permission.
func callerHas(r *http.Request, perm rbac.Permission) bool {
	id, ok := rbacIdentityFromRequest(r)
	return !ok || id.Has(perm)
}

// simulateServing resolves the request against the serving configuration with
// the router itself, scoped to one listener. It returns the listeners that
// accept the host, because the tail records none.
//
// Routing uses the effective configuration, so the selection is the one that
// serves; everything shown is projected from the published, unresolved
// configuration at the same coordinates, as status does, so an expanded
// secret reference never reaches a status:read caller.
func (s *Server) simulateServing(live server.LiveSnapshot, scope adminapi.DiagnosisScope) (diagnose.Simulation, []string) {
	return s.simulateServingWithCache(&s.diagnoseRouters, live, scope)
}

func (s *Server) simulateConfiguredSource(source *config.Config, scope adminapi.DiagnosisScope) (diagnose.Simulation, []string) {
	var cache diagnoseRouterCache
	return s.simulateServingWithCache(&cache, server.LiveSnapshot{
		RawConfig: source, EffectiveConfig: source,
	}, scope)
}

func (s *Server) simulateServingWithCache(cache *diagnoseRouterCache, live server.LiveSnapshot, scope adminapi.DiagnosisScope) (diagnose.Simulation, []string) {
	cfg := live.EffectiveConfig
	if cfg == nil {
		return diagnose.Simulation{Problem: "no serving configuration is published."}, nil
	}
	rt, err := cache.get(live.Generation, cfg)
	if err != nil {
		return diagnose.Simulation{Problem: "the serving configuration could not be compiled into a routing table."}, nil
	}
	listeners := rt.ListenersForHost(scope.Host)
	listen := scope.Listen
	if listen == "" {
		switch len(listeners) {
		case 0:
			return diagnose.Simulation{Problem: "no listener accepts host " + scope.Host + ".", ServesSentPath: true, Determinate: true}, listeners
		case 1:
			listen = listeners[0]
		default:
			return diagnose.Simulation{Problem: fmt.Sprintf("%d listeners accept host %s; name one with listen.", len(listeners), scope.Host)}, listeners
		}
	}
	req := syntheticRequest(routeTestRequest{Method: scope.Method, Host: scope.Host, Path: scope.Path})
	if scope.Scheme == "https" {
		req.TLS = &tls.ConnectionState{}
	}
	ex := rt.ExplainListener(listen, scope.Host, req)
	if !ex.ServerMatched {
		return diagnose.Simulation{Problem: "no server block on the selected listener accepts host " + scope.Host + ".", ServesSentPath: true, Determinate: true}, listeners
	}
	raw := live.RawConfig
	if cfg.Servers[ex.ServerIndex].RedirectHTTPS != 0 && scope.Scheme == "http" {
		if !alignedServer(raw, cfg, ex.ServerIndex) {
			return diagnose.Simulation{
				Problem:        "the published configuration does not align with the serving one, so the selection is not shown.",
				Candidates:     len(ex.Candidates),
				ServesSentPath: true,
			}, listeners
		}
		return diagnose.Simulation{
			Selected: &adminapi.DiagnosisSelection{
				Listen: raw.Servers[ex.ServerIndex].Listen, ServerNames: raw.Servers[ex.ServerIndex].ServerNames,
				ServerIndex: ex.ServerIndex, LocationIndex: -1,
				MatchType: "listener", Action: adminapi.DiagnosisActionRedirectHTTPS,
			},
			Scheme:         "http",
			BackendsKnown:  true,
			ServesSentPath: true,
			Determinate:    true,
		}, listeners
	}
	if !alignedServer(raw, cfg, ex.ServerIndex) {
		return diagnose.Simulation{Problem: "the published configuration does not align with the serving one, so the selection is not shown.", Candidates: len(ex.Candidates)}, listeners
	}
	if why := unevaluatedPredicates(raw, cfg, ex, scope.Method); len(why) > 0 {
		return diagnose.Simulation{Indeterminate: why, Problem: "the selection depends on request headers or query parameters.", Candidates: len(ex.Candidates)}, listeners
	}
	selected, ok := ex.SelectedCandidate()
	if ex.PacingRefusal != nil {
		selected, ok = *ex.PacingRefusal, true
	}
	if !ok {
		return diagnose.Simulation{Problem: "no location matches " + scope.Path + ".", Candidates: len(ex.Candidates), Determinate: true}, listeners
	}
	srv := &raw.Servers[ex.ServerIndex]
	lp := projectLocation(raw, srv, &srv.Locations[selected.LocationIndex])
	effectiveLoc := &cfg.Servers[ex.ServerIndex].Locations[selected.LocationIndex]
	selection := &adminapi.DiagnosisSelection{
		Listen: srv.Listen, ServerNames: srv.ServerNames,
		ServerIndex: ex.ServerIndex, LocationIndex: selected.LocationIndex,
		MatchType: lp.Type, Match: lp.Match,
	}
	if effectiveLoc.RouteID != nil {
		selection.RouteID = *effectiveLoc.RouteID
	}
	var targetRedacted bool
	var backends []string
	backendsKnown := true
	if effectiveLoc.Withdrawn {
		selection.Action = adminapi.DiagnosisActionWithdrawn
	} else if ex.RewriteRedirect {
		selection.Action = adminapi.DiagnosisActionRewriteRedirect
	} else if ex.PacingRefusal != nil {
		selection.Action = adminapi.DiagnosisActionPacingMethodRefusal
	} else {
		selection.Action = lp.Action
		selection.Target, selection.Upstream, targetRedacted = diagnoseTarget(raw, lp.Action, lp.Target)
		backends, backendsKnown = servingBackends(cfg, effectiveLoc)
	}
	sim := diagnose.Simulation{
		Selected:       selection,
		PacingAllow:    ex.PacingAllow,
		Candidates:     len(ex.Candidates),
		Determinate:    true,
		TargetRedacted: targetRedacted,
		Scheme:         "http",
		Generation:     live.Generation,
		Backends:       backends,
		BackendsKnown:  backendsKnown,
		Location:       effectiveLoc,
		ServingListen:  cfg.Servers[ex.ServerIndex].Listen,
		CachePath:      ex.RewrittenPath,
	}
	if lp.Secure {
		sim.Scheme = "https"
	}
	return sim, listeners
}

// alignedServer reports whether the published configuration has the same
// server block and locations at index si as the serving one, so a coordinate
// the router returns names the same location in both.
func alignedServer(raw, eff *config.Config, si int) bool {
	if raw == nil || si >= len(raw.Servers) || si >= len(eff.Servers) {
		return false
	}
	a, b := raw.Servers[si].Locations, eff.Servers[si].Locations
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Match.Type != b[i].Match.Type || len(a[i].Match.Headers) != len(b[i].Match.Headers) || len(a[i].Match.Query) != len(b[i].Match.Query) {
			return false
		}
	}
	return true
}

// unevaluatedPredicates names the missing routing inputs on visited candidates,
// including the headers that let a CORS preflight bypass a methods rejection.
func unevaluatedPredicates(raw, effective *config.Config, ex router.Explanation, method string) []string {
	var out []string
	record := func(c router.RouteCandidate, method string) {
		m := raw.Servers[c.ServerIndex].Locations[c.LocationIndex].Match
		loc := effective.Servers[c.ServerIndex].Locations[c.LocationIndex]
		preflight := method == http.MethodOptions &&
			((c.Rejection == "match.methods" && config.LocationPreflightWidening(loc)) ||
				(c.Selected && ex.PacingRefusal != nil && !ex.RewriteRedirect && loc.CORS != nil && loc.CORS.Enabled))
		if !preflight && !c.Selected && !strings.HasPrefix(c.Rejection, "match.headers") && !strings.HasPrefix(c.Rejection, "match.query") {
			return
		}
		var fields []string
		if preflight {
			fields = append(fields, "CORS preflight (Origin and Access-Control-Request-Method)")
		}
		if len(m.Headers) > 0 {
			fields = append(fields, "match.headers")
		}
		if len(m.Query) > 0 {
			fields = append(fields, "match.query")
		}
		if len(fields) > 0 {
			detail := fmt.Sprintf("%s location %s %s", normalizedMatchType(m.Type), m.Path, strings.Join(fields, " and "))
			if !slices.Contains(out, detail) {
				out = append(out, detail)
			}
		}
	}
	for _, c := range ex.Candidates {
		record(c, method)
	}
	for _, c := range ex.RefusalCandidates {
		record(c, http.MethodPost)
	}
	return out
}

func normalizedMatchType(t string) string {
	if t == "" {
		return "prefix"
	}
	return t
}

// diagnoseTarget is the single projection of a selected target into a
// finding. The target is redacted first, and the pool name is derived only
// from that redacted text and shown only when it names a configured pool, so
// neither field can carry credentials, a query or a fragment.
func diagnoseTarget(raw *config.Config, action, target string) (string, string, bool) {
	safe := redactTarget(target)
	if action != "proxy" && action != "grpc" {
		return safe, "", safe != target
	}
	_, rest, ok := strings.Cut(safe, "://")
	if !ok {
		return safe, "", safe != target
	}
	host := rest[:authorityEnd(rest)]
	if strings.Contains(host, "@") {
		return safe, "", safe != target
	}
	for i := range raw.Upstreams {
		if raw.Upstreams[i].Name == host {
			return safe, host, safe != target
		}
	}
	return safe, "", safe != target
}

// servingBackends returns the attempt labels the location can reach in the
// effective configuration, as the proxy records them. The set is used only for
// comparison and is never shown, so resolved addresses stay out of the
// finding. A discovered pool has no static set.
func servingBackends(cfg *config.Config, loc *config.LocationConfig) ([]string, bool) {
	if loc.ProxyPass == "" {
		return nil, true
	}
	u, err := url.Parse(loc.ProxyPass)
	if err != nil || u.Host == "" {
		return nil, true
	}
	for i := range cfg.Upstreams {
		up := &cfg.Upstreams[i]
		if up.Name != u.Host {
			continue
		}
		if up.Discovery != nil && up.Discovery.Type != "" && up.Discovery.Type != "static" {
			return nil, false
		}
		labels := make([]string, 0, len(up.Servers))
		for _, srv := range up.Servers {
			labels = append(labels, upstream.ServerLabel(srv.Address, u.Scheme))
		}
		return labels, true
	}
	return []string{upstream.ServerLabel(u.Host, u.Scheme)}, true
}

// redactTarget hides what a target may carry literally: URL userinfo and
// everything after the path. It works on the text rather than a parsed URL,
// so absolute, protocol-relative ("//host/x") and relative ("/x?token=…")
// redirect targets, socket addresses and values url.Parse rejects are all
// redacted. Unresolved references, such as a ${env:NAME} host, are shown as
// status shows them.
func redactTarget(target string) string {
	prefix, rest := "", target
	if scheme, after, ok := strings.Cut(target, "://"); ok && !strings.ContainsAny(scheme, "/?#") {
		prefix, rest = scheme+"://", after
	} else if strings.HasPrefix(target, "//") {
		prefix, rest = "//", target[2:]
	}
	tail := rest
	if prefix != "" {
		end := authorityEnd(rest)
		authority := rest[:end]
		if at := strings.LastIndex(authority, "@"); at >= 0 {
			authority = "REDACTED" + authority[at:]
		}
		prefix += authority
		tail = rest[end:]
	}
	if q := strings.IndexAny(tail, "?#"); q >= 0 {
		tail = tail[:q] + "?REDACTED"
	}
	return prefix + tail
}

func authorityEnd(s string) int {
	if end := strings.IndexAny(s, "/?#"); end >= 0 {
		return end
	}
	return len(s)
}

// diagnoseRouterCache compiles the routing table once per serving generation.
// Concurrent diagnoses of a generation share one build.
type diagnoseRouterCache struct {
	mu    sync.Mutex
	gen   uint64
	cfg   *config.Config
	ready chan struct{}
	rt    *router.Router
	err   error
}

func (c *diagnoseRouterCache) get(gen uint64, cfg *config.Config) (*router.Router, error) {
	c.mu.Lock()
	if c.ready == nil || c.gen != gen || c.cfg != cfg {
		c.gen, c.cfg, c.ready = gen, cfg, make(chan struct{})
		ready := c.ready
		c.mu.Unlock()
		rt, err := router.New(cfg, nil, nil, nil, nil)
		c.mu.Lock()
		if c.ready == ready {
			c.rt, c.err = rt, err
		}
		c.mu.Unlock()
		close(ready)
		return rt, err
	}
	ready := c.ready
	c.mu.Unlock()
	<-ready
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ready != ready {
		// A newer generation replaced the entry; compile this one directly.
		return router.New(cfg, nil, nil, nil, nil)
	}
	return c.rt, c.err
}

func freshRequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	return "diag-" + hex.EncodeToString(b[:])
}

// cacheDecisionAccess decides on the handler goroutine whether the caller may
// read cache decisions. It mirrors POST /api/v1/cache/inspect: inspection
// needs cache:inspect and an admin token or RBAC, never open access.
func (s *Server) cacheDecisionAccess(r *http.Request) (diagnose.CacheReadState, string) {
	denied := "missing permission " + diagnose.PermCacheInspect
	if access, isMCP := s.mcpCacheAccess(r.Context()); isMCP {
		if access {
			return diagnose.CacheRead, ""
		}
		return diagnose.CacheDenied, denied
	}
	snap := s.currentAuth()
	switch snap.mode {
	case authModeRBAC:
		// Like cache inspection, authorize the live credential against the
		// current policy rather than the identity the route gate attached.
		ctxID, ok := rbacIdentityFromRequest(r)
		bearer := adminAuthorization(r)
		if !ok || (bearer == "" && !adminoidc.CookiePresented(r)) {
			return diagnose.CacheDenied, denied
		}
		authID, err := authenticateAdminRBAC(r, snap, bearer, time.Now())
		if err != nil || (ctxID.Principal != "" && authID.Principal != ctxID.Principal) || !snap.policy.Authorize(authID, rbac.CacheInspect) {
			return diagnose.CacheDenied, denied
		}
		return diagnose.CacheRead, ""
	case authModeLegacy:
		if checkLegacyToken(r, snap.cfg.Token) {
			return diagnose.CacheRead, ""
		}
		return diagnose.CacheDenied, denied
	}
	return diagnose.CacheDenied, "cache inspection requires an admin token or RBAC authentication"
}

// confirmCacheDecisions repeats cache inspection's post-read check before the
// decisions are returned: the live credential must still hold cache:inspect,
// and authorization must not have changed since the access check. Otherwise
// the decisions are dropped.
func (s *Server) confirmCacheDecisions(r *http.Request, before *authSnapshot, in *diagnose.CacheInput) {
	state, detail := s.cacheDecisionAccess(r)
	if state == diagnose.CacheRead && s.currentAuth() != before {
		state, detail = diagnose.CacheUnavailable, "authorization changed during the cache read; diagnose again"
	} else if state != diagnose.CacheRead {
		detail = diagnose.PermCacheInspect + " was revoked during the cache read"
	}
	if state != diagnose.CacheRead {
		in.State, in.Detail, in.Decisions = state, detail, nil
		s.recordAudit(r, "cache.inspect", "cache", "denied", "cache diagnosis decisions withheld: "+detail)
		return
	}
	s.recordAudit(r, "cache.inspect", "cache", "success", "bounded decision read for a cache diagnosis")
}

// diagnoseCachePolicy projects whether the serving configuration lets the
// cache handle the request, as the handler factory wraps it. It reports
// switches only.
func diagnoseCachePolicy(cfg *config.Config, sim diagnose.Simulation, method string) *adminapi.DiagnosisCachePolicy {
	if cfg == nil || sim.Selected == nil {
		return nil
	}
	p := &adminapi.DiagnosisCachePolicy{
		Enabled:         cfg.Cache.Enabled,
		DecisionSamples: cfg.Cache.DecisionSamples,
		MethodCacheable: method == http.MethodGet || method == http.MethodHead,
	}
	switch sim.Selected.Action {
	case adminapi.DiagnosisActionRedirectHTTPS, adminapi.DiagnosisActionRewriteRedirect,
		adminapi.DiagnosisActionWithdrawn, adminapi.DiagnosisActionPacingMethodRefusal:
		return p
	}
	loc := sim.Location
	if loc == nil {
		return p
	}
	action, _ := router.ActionOf(*loc)
	p.ActionCacheable = action == router.ActionProxy || action == router.ActionFastCGI || action == router.ActionPlugin
	p.Route = loc.Cache && !loc.Withdrawn
	p.CookieBypass = loc.CachePolicy != nil && (len(loc.CachePolicy.BypassCookies) > 0 || loc.CachePolicy.BypassAnyCookie)
	return p
}

// inspectionHost is the spelling cache inspection lists host's entries
// under: the client's Host, port included, when a host selector accepts it,
// else the routed host ("example.com." and "example.com:080" are refused),
// else none, as without a serving configuration.
func inspectionHost(host string, cfg *config.Config) diagnose.CacheInspectTarget {
	if cfg == nil {
		return diagnose.CacheInspectTarget{Refused: true}
	}
	selects := func(h string) (string, bool) {
		sel, err := cache.ParseInspectionSelector(cache.Selector{Kind: cache.SelectorHost, Host: h}, cfg)
		return sel.Host, err == nil && configuredInspectionScope(sel, cfg)
	}
	if h, ok := selects(host); ok {
		return diagnose.CacheInspectTarget{Host: h}
	}
	if canonical := middleware.CanonicalHTTPHost(host); canonical != "" {
		if h, ok := selects(canonical); ok {
			return diagnose.CacheInspectTarget{Host: h, Routed: true}
		}
	}
	return diagnose.CacheInspectTarget{Refused: true}
}

// observeCache reads the sampled cache decisions for the diagnosed host and
// path through the same bounded inspector as cache inspection. It reads
// nothing when the cache does not handle the request, the caller may not
// inspect, or samples are off. read reports whether the decisions were read.
func (s *Server) observeCache(ctx context.Context, cfg *config.Config, sim diagnose.Simulation, scope adminapi.DiagnosisScope, access diagnose.CacheReadState, detail string) (in diagnose.CacheInput, read bool) {
	in.Policy = diagnoseCachePolicy(cfg, sim, scope.Method)
	p := in.Policy
	if p == nil || !p.Enabled || !p.Route || !p.ActionCacheable || !p.MethodCacheable {
		return in, false
	}
	if access != diagnose.CacheRead {
		in.State, in.Detail = access, detail
		return in, false
	}
	if !p.DecisionSamples {
		return in, false
	}
	inspector, ok := s.deps.Cache.(cacheInspector)
	if !ok {
		in.State = diagnose.CacheUnavailable
		return in, false
	}
	// A rewriting location keys the cache on the rewritten path; each
	// decision there records the path its client sent.
	// The router canonicalizes the path before selection, so the cache records
	// /app//page as /app/page.
	path := scope.Path
	if !sim.ServesSentPath {
		path = router.CanonicalPath(path)
	}
	if sim.CachePath != "" {
		path = sim.CachePath
	}
	// The cache keys decisions by the client's escaped request URI and Host,
	// while the scope, the access log and the client path carry the decoded
	// path. Any path has several escaped spellings (/app/%70age is /app/page)
	// and the Host may carry the listener port, so decisions are read for
	// the host on any port and compared decoded below.
	host := scope.Host
	if canonical := middleware.CanonicalHTTPHost(host); canonical != "" {
		host = canonical
	}
	sel, err := cache.DecisionHostSelector(host, cfg)
	if err != nil || !configuredInspectionScope(sel, cfg) {
		in.State, in.Detail = diagnose.CacheUnscoped, "cache inspection needs a server block that names host "+scope.Host+" explicitly"
		return in, false
	}
	if s.inspectionBuilders.Add(1) > 2 {
		s.inspectionBuilders.Add(-1)
		in.State = diagnose.CacheBusy
		return in, false
	}
	data, err := inspector.InspectScope(ctx, sel)
	s.inspectionBuilders.Add(-1)
	if err != nil {
		in.State, in.Detail = diagnose.CacheUnavailable, "cache inspection was cancelled or unavailable"
		return in, false
	}
	for _, d := range data.Decisions {
		decoded := d.Path
		if strings.IndexByte(decoded, '%') >= 0 {
			if p, err := url.PathUnescape(decoded); err == nil {
				decoded = p
			}
		}
		if decoded != path {
			continue
		}
		// The router serves Host spellings ("example.com.", "example.com:080")
		// that a host selector refuses or matches only exactly; inspection of
		// such a decision names the selected host instead.
		recorded, unlisted := d.Host, false
		if d.Host != "" {
			exact, err := cache.ParseInspectionSelector(cache.Selector{Kind: cache.SelectorHost, Host: d.Host}, cfg)
			if err != nil || exact.Host != d.Host || !configuredInspectionScope(exact, cfg) {
				recorded, unlisted = sel.Host, true
			}
		}
		in.Decisions = append(in.Decisions, diagnose.CacheDecision{Reason: d.Reason, Stage: d.Stage, NextStep: d.NextStep, Time: d.ObservedAt, HasQuery: d.HasQuery, RequestID: d.RequestID, Exchange: d.Exchange, Refresh: d.Refresh, Method: d.Method, Listen: d.Listen,
			Path: decoded, ClientPath: d.ClientPath, Generation: d.Generation, RecordedHost: recorded, RecordedPath: d.Path, HostUnlisted: unlisted})
	}
	// Inspection gives insertion order, oldest first. Break timestamp ties
	// with that order so later outcomes follow their causes even on coarse clocks.
	slices.Reverse(in.Decisions)
	sort.SliceStable(in.Decisions, func(i, j int) bool { return in.Decisions[i].Time.After(in.Decisions[j].Time) })
	in.Overwritten = slices.Contains(data.Warnings, "decision_samples_overwritten")
	in.State = diagnose.CacheRead
	return in, true
}
