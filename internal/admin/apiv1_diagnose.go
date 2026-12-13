// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/diagnose"
	"jul/internal/middleware"
	"jul/internal/observability"
	"jul/internal/rbac"
	"jul/internal/router"
	"jul/internal/server"
)

// diagnoseBudget is the approved duration budget; tests shorten it.
var diagnoseBudget = diagnose.MaxDuration

// handleV1Diagnose explains one request against the serving snapshot and the
// access-log tail (#792). It reads evidence only: it sends no traffic, changes
// no state and never consults the configuration file on disk. The route needs
// status:read; request evidence additionally needs observability:read, and a
// caller without it still receives the simulation.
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
	d.Provenance.DurationMs = time.Since(start).Milliseconds()
	writeAPIJSON(w, http.StatusOK, d)
}

func normalizeDiagnoseScope(req adminapi.DiagnoseRequest) (adminapi.DiagnosisScope, string) {
	sc := adminapi.DiagnosisScope{
		Method:         strings.ToUpper(strings.TrimSpace(req.Method)),
		Host:           strings.TrimSpace(req.Host),
		Path:           req.Path,
		Listen:         strings.TrimSpace(req.Listen),
		RequestID:      strings.TrimSpace(req.RequestID),
		IntendedTarget: strings.TrimSpace(req.IntendedTarget),
	}
	if sc.Method == "" {
		sc.Method = http.MethodGet
	}
	switch {
	case len(sc.Method) > 16 || strings.Trim(sc.Method, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "":
		return sc, "method must be an HTTP method name of at most 16 letters"
	case sc.Host == "" || len(sc.Host) > 261 || strings.ContainsAny(sc.Host, " \t\r\n/"):
		return sc, "host is required and must be a host name with an optional port"
	case !strings.HasPrefix(sc.Path, "/") || len(sc.Path) > 2048 || strings.ContainsAny(sc.Path, "?# \t\r\n"):
		return sc, "path is required, must start with / and must not include a query or fragment"
	case sc.RequestID != "" && !middleware.ValidRequestID(sc.RequestID):
		return sc, "request_id must be a token of at most 128 bytes, as Jul keeps in X-Request-ID"
	case len(sc.Listen) > 261 || len(sc.IntendedTarget) > 2048:
		return sc, "listen or intended_target is too long"
	}
	return sc, ""
}

// diagnose gathers the bounded evidence and classifies it. The error is
// non-nil only when ctx ended; reads counts the reads that completed.
func (s *Server) diagnose(ctx context.Context, r *http.Request, scope adminapi.DiagnosisScope, req adminapi.DiagnoseRequest) (adminapi.Diagnosis, int, error) {
	live := s.liveSnapshot()
	in := diagnose.Input{
		Scope:       scope,
		Target:      s.diagnosisTarget(live),
		ActivatedAt: live.ActivatedAt,
		SentUnder:   req.SentUnder,
		Expected:    req.Target,
		Now:         time.Now(),
		Provenance:  adminapi.DiagnosisProvenance{Build: s.deps.Version},
	}
	in.Key.Method = scope.Method
	in.Key.Host, in.Key.Path = observability.TailForm(scope.Host, scope.Path)
	if diagnose.TargetMismatch(req.Target, in.Target) {
		return diagnose.Diagnose(in), 0, nil
	}

	principal := s.callerPrincipal(r)
	if _, busy := s.diagnoses.LoadOrStore(principal, struct{}{}); busy {
		in.Simulation.Problem = "not run: another diagnosis by this principal is in progress."
		in.Observation = diagnose.Observation{State: diagnose.ObservationLimit, Limit: "concurrency"}
		return diagnose.Diagnose(in), 0, nil
	}
	defer s.diagnoses.Delete(principal)

	reads := 0
	in.Simulation, in.HostListeners = simulateServing(live.EffectiveConfig, scope)
	reads++
	if ctx.Err() != nil {
		return s.diagnoseStopped(ctx, in, reads)
	}
	in.FreshRequestID = freshRequestID()
	in.Observation = s.observeTail(ctx, r, scope.RequestID, live.EffectiveConfig)
	if in.Observation.State == diagnose.ObservationRead {
		reads++
	}
	if ctx.Err() != nil {
		return s.diagnoseStopped(ctx, in, reads)
	}
	after := s.liveSnapshot()
	in.TargetChanged = after.Generation != live.Generation || s.servingVersionOf(after) != in.Target.ServingVersion
	in.Provenance.EvidenceReads = reads
	return diagnose.Diagnose(in), reads, nil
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
	return adminapi.DiagnosisTarget{Kind: "serving", ServingVersion: s.servingVersionOf(live), BootID: s.bootID()}
}

// observeTail reads at most diagnose.MaxRecords tail entries and
// diagnose.MaxBytes of their serialized form, keeping those that carry id.
func (s *Server) observeTail(ctx context.Context, r *http.Request, id string, cfg *config.Config) diagnose.Observation {
	switch {
	case id == "":
		return diagnose.Observation{State: diagnose.ObservationNotRequested}
	case !callerHas(r, rbac.ObservabilityRead):
		return diagnose.Observation{State: diagnose.ObservationDenied}
	case cfg != nil && !cfg.Observability.AccessLog.IsEnabled():
		return diagnose.Observation{State: diagnose.ObservationDisabled}
	case s.deps.RecentLogs == nil:
		return diagnose.Observation{State: diagnose.ObservationUnreadable}
	}
	entries := s.deps.RecentLogs(diagnose.MaxRecords)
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
		if bytes += len(raw); bytes > diagnose.MaxBytes {
			return diagnose.Observation{State: diagnose.ObservationLimit, Limit: "bytes", Records: i, Bytes: bytes - len(raw)}
		}
		if e.RequestID == id {
			obs.Matches = append(obs.Matches, diagnose.Record{
				Time: e.Time, Method: e.Method, Host: e.Host, Path: e.Path,
				Status: e.Status, UpstreamReason: e.UpstreamReason,
			})
		}
	}
	obs.Records, obs.Bytes = len(entries), bytes
	return obs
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
func simulateServing(cfg *config.Config, scope adminapi.DiagnosisScope) (diagnose.Simulation, []string) {
	if cfg == nil {
		return diagnose.Simulation{Problem: "no serving configuration is published."}, nil
	}
	rt, err := router.New(cfg, nil, nil, nil, nil)
	if err != nil {
		return diagnose.Simulation{Problem: "the serving configuration could not be compiled into a routing table."}, nil
	}
	listeners := rt.ListenersForHost(scope.Host)
	listen := scope.Listen
	if listen == "" {
		switch len(listeners) {
		case 0:
			return diagnose.Simulation{Problem: "no listener accepts host " + scope.Host + "."}, listeners
		case 1:
			listen = listeners[0]
		default:
			return diagnose.Simulation{Problem: fmt.Sprintf("%d listeners accept host %s; name one with listen.", len(listeners), scope.Host)}, listeners
		}
	}
	ex := rt.ExplainListener(listen, scope.Host, syntheticRequest(routeTestRequest{Method: scope.Method, Host: scope.Host, Path: scope.Path}))
	if !ex.ServerMatched {
		return diagnose.Simulation{Problem: "no server block on " + listen + " accepts host " + scope.Host + "."}, listeners
	}
	selected, ok := ex.SelectedCandidate()
	if !ok {
		return diagnose.Simulation{Problem: "no location on " + listen + " matches " + scope.Path + ".", Candidates: len(ex.Candidates)}, listeners
	}
	srv := &cfg.Servers[ex.ServerIndex]
	lp := projectLocation(cfg, srv, &srv.Locations[selected.LocationIndex])
	sim := diagnose.Simulation{
		Selected: &adminapi.DiagnosisSelection{
			Listen: srv.Listen, MatchType: lp.Type, Match: lp.Match,
			Action: lp.Action, Target: lp.Target, Upstream: lp.Upstream,
		},
		Candidates: len(ex.Candidates),
		Scheme:     "http",
	}
	if lp.Secure {
		sim.Scheme = "https"
	}
	return sim, listeners
}

func freshRequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	return "diag-" + hex.EncodeToString(b[:])
}
