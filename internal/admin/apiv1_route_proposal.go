// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"net/http"
	"reflect"
	"strings"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/rbac"
	"jul/internal/server"
)

const (
	proposalListen    = "127.0.0.1:18081"
	proposalHost      = "127.0.0.1:18081"
	proposalPath      = "/api/"
	proposalPortal    = "http://127.0.0.1:18082"
	proposalAPITarget = "http://127.0.0.1:18083"
)

type routeCorrectionProposalResponse struct {
	Schema       string                             `json:"schema"`
	Action       string                             `json:"action"`
	State        string                             `json:"state"`
	FindingCode  string                             `json:"finding_code"`
	RequestID    string                             `json:"request_id"`
	Target       adminapi.DiagnosisTarget           `json:"target"`
	Authority    adminapi.ProposalAuthority         `json:"authority"`
	BaseVersion  string                             `json:"base_version"`
	Operation    *adminapi.RouteCorrectionOperation `json:"operation,omitempty"`
	Assessment   patchPreviewResponse               `json:"assessment"`
	Handoff      string                             `json:"handoff"`
	Selective    *adminapi.SelectiveProposalReview  `json:"selective,omitempty"`
	Patch        *adminapi.SelectivePatchOperation  `json:"patch_operation,omitempty"`
	NativeIntent *adminapi.NativeSharingIntent      `json:"native_intent,omitempty"`
}

func (s *Server) handleV1RouteCorrectionProposal(w http.ResponseWriter, r *http.Request) {
	if !requireExternalMethod(w, r, http.MethodPost) {
		return
	}
	for _, permission := range []rbac.Permission{rbac.StatusRead, rbac.ObservabilityRead} {
		if !callerHas(r, permission) {
			writeAPIError(w, r, adminapi.New(adminapi.CodeForbidden).WithDetails(
				adminapi.Details{RequiredPermission: string(permission)},
			))
			return
		}
	}
	if !patchReadAvailable(s) {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeNotImplemented, "Structured patch preview is unavailable."))
		return
	}
	authGenerationBefore := s.AuthGeneration()

	var req adminapi.RouteCorrectionProposalRequest
	if _, apiErr := readV1JSON(w, r, &req); apiErr != nil {
		writeAPIError(w, r, apiErr)
		return
	}
	if req.Selective != nil {
		result, err := s.reviewSelectiveProposal(r, req, nil)
		if err != nil {
			writeAPIError(w, r, err)
			return
		}
		writeAPIJSON(w, http.StatusOK, result)
		return
	}
	if req.Action != adminapi.RouteCorrectionProposalReview && req.Action != adminapi.RouteCorrectionProposalExport {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeInvalidRequest, "action must be review or export."))
		return
	}
	if !eligibleRouteCorrectionFinding(req.Finding) {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeInvalidRequest,
			"Only a current S1 wrong-route finding for GET /api/ is eligible; nothing was changed."))
		return
	}
	bound := req.BaseVersion != "" || req.Authority != nil
	if req.Action == adminapi.RouteCorrectionProposalExport && (req.BaseVersion == "" || req.Authority == nil) {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeInvalidRequest,
			"export requires the reviewed base_version and authority binding."))
		return
	}
	if bound && (req.BaseVersion == "" || req.Authority == nil) {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeInvalidRequest,
			"base_version and authority must be supplied together."))
		return
	}

	diagnoseReq := adminapi.DiagnoseRequest{
		Method:         req.Finding.Scope.Method,
		Scheme:         req.Finding.Scope.Scheme,
		Host:           req.Finding.Scope.Host,
		Path:           req.Finding.Scope.Path,
		Listen:         req.Finding.Scope.Listen,
		RequestID:      req.Finding.Scope.RequestID,
		IntendedTarget: req.Finding.Scope.IntendedTarget,
		Target:         &req.Finding.Target,
	}
	scope, msg := normalizeDiagnoseScope(diagnoseReq)
	if msg != "" {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeInvalidRequest, "%s", msg))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), diagnoseBudget)
	defer cancel()
	fresh, _, err := s.diagnose(ctx, r, scope, diagnoseReq)
	if err != nil {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeOperationFailed, "The selected diagnosis could not be revalidated."))
		return
	}
	if !eligibleRouteCorrectionFinding(fresh) {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeStaleEvidence,
			"The selected diagnosis is no longer current or its S1 evidence changed. Run Diagnose again."))
		return
	}

	status := s.currentAuthority()
	authorityBefore := proposalAuthority(status)
	if bound && *req.Authority != authorityBefore {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeStaleEvidence,
			"Configuration authority changed after review. Run Diagnose and review the proposal again."))
		return
	}
	if authorityBefore.Mode != "managed" && authorityBefore.Mode != "file_owned" {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeOperationFailed, "Configuration authority is unavailable."))
		return
	}
	if status.Drift || status.DiskParseError != "" ||
		strings.Contains(status.ConfigState, "drift") ||
		strings.Contains(status.ConfigState, "inconsistent") {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeDriftDetected,
			"Configuration authority is drifted or inconsistent; resolve it before proposing a correction."))
		return
	}

	state, err := s.currentWriteState(false)
	if err != nil {
		s.writeV1PatchExecutionError(w, r, &patchBaselineError{Err: err}, req.BaseVersion)
		return
	}
	if bound && req.BaseVersion != state.Version {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeStaleBaseVersion,
			"The editable configuration changed after review. Rebuild the proposal against the current source.").
			WithDetails(adminapi.Details{BaseVersion: req.BaseVersion, CurrentVersion: state.Version}))
		return
	}
	if !approvedS1SourceRoute(state.Config) {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeStaleEvidence,
			"The editable source no longer contains the unmodified S1 route. Inspect the source and run Diagnose again."))
		return
	}

	op := patchRequest{
		Op: "location_remove", Listen: proposalListen,
		ServerNames: []string{}, MatchType: "exact", Path: proposalPath,
	}
	requestContext := &ApplyRequestContext{}
	_, execution, err := s.executeCurrentPatchBatch(
		ctx, requestContext, false, state.Version, []patchRequest{op},
	)
	if err != nil {
		s.writeV1PatchExecutionError(w, r, err, state.Version)
		return
	}
	evidenceCurrent := func(authority ConfigAuthorityStatus) bool {
		live := s.liveSnapshot()
		return execution.BaseVersion == state.Version &&
			requestContext.LiveGeneration == fresh.Target.Generation &&
			live.Generation == fresh.Target.Generation &&
			s.servingVersionOf(live) == fresh.Target.ServingVersion &&
			s.bootID() == fresh.Target.BootID &&
			requestContext.AuthGeneration == authGenerationBefore &&
			requestContext.AuthGeneration == s.AuthGeneration() &&
			authorityBefore == proposalAuthority(authority)
	}
	if !evidenceCurrent(s.currentAuthority()) {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeStaleEvidence,
			"The serving target, authorization, or configuration authority changed during review. Run Diagnose again."))
		return
	}
	diffOnlyRemovesS1Route := routeCorrectionDiffOnlyRemovesS1Route(execution)
	candidateMatches := candidateSelectsS1Target(s, execution, fresh)
	if !execution.Valid || len(execution.OperationSummaries) != 1 ||
		!diffOnlyRemovesS1Route || !candidateMatches {
		state := "blocked"
		if !execution.Valid {
			state = "invalid"
		}
		response := routeCorrectionProposalResponse{
			Schema: adminapi.RouteCorrectionProposalSchemaV1,
			Action: req.Action, State: state, FindingCode: fresh.Code,
			RequestID: fresh.Scope.RequestID, Target: fresh.Target, Authority: authorityBefore,
			BaseVersion: execution.BaseVersion,
			Assessment:  s.patchPreviewResponseForRequest(r, execution),
			Handoff:     "No export is available. Inspect the native validation, diff, and lifecycle results, then diagnose again.",
		}
		if req.Action == adminapi.RouteCorrectionProposalExport {
			writeAPIError(w, r, adminapi.Errorf(adminapi.CodeValidationFailed,
				"The candidate is invalid or does not remove exactly the intended route. No patch was exported."))
			return
		}
		writeAPIJSON(w, http.StatusOK, response)
		return
	}

	response := routeCorrectionProposalResponse{
		Schema: adminapi.RouteCorrectionProposalSchemaV1,
		Action: req.Action, State: "reviewed", FindingCode: fresh.Code,
		RequestID: fresh.Scope.RequestID, Target: fresh.Target, Authority: authorityBefore,
		BaseVersion: execution.BaseVersion,
		Assessment:  s.patchPreviewResponseForRequest(r, execution),
		Handoff:     proposalHandoff(authorityBefore.Mode),
	}
	if req.Action == adminapi.RouteCorrectionProposalExport {
		response.State = "exported"
		response.Operation = &adminapi.RouteCorrectionOperation{
			Op: "location_remove", Listen: proposalListen, ServerNames: []string{},
			MatchType: "exact", Path: proposalPath,
		}
	}
	// Source edits need not change the serving generation.
	current, err := s.currentWriteState(false)
	if err != nil {
		s.writeV1PatchExecutionError(w, r, &patchBaselineError{Err: err}, state.Version)
		return
	}
	if current.Version != execution.BaseVersion {
		s.writeV1PatchExecutionError(w, r, &patchVersionConflictError{CurrentVersion: current.Version}, execution.BaseVersion)
		return
	}
	authorityAfter := s.currentAuthorityForConfig(current.Config)
	if !evidenceCurrent(authorityAfter) {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeStaleEvidence,
			"The serving target, authorization, or configuration authority changed during review. Run Diagnose again."))
		return
	}
	writeAPIJSON(w, http.StatusOK, response)
}

func routeCorrectionDiffOnlyRemovesS1Route(execution patchBatchExecution) bool {
	if len(execution.Diff.Removals) != 1 ||
		len(execution.Diff.Additions) != 0 {
		return false
	}
	for _, entry := range execution.Diff.Modifications {
		if entry.Before != "" || entry.After != "" ||
			!strings.HasPrefix(entry.Name, "servers.*.locations.*.") {
			return false
		}
	}
	return true
}

func eligibleRouteCorrectionFinding(d adminapi.Diagnosis) bool {
	if d.Schema != adminapi.DiagnosisSchemaV1 ||
		(d.Scope.Question != "" && d.Scope.Question != adminapi.DiagnosisQuestionRoute) ||
		d.Code != adminapi.DiagnosisRouteUnexpectedSelection ||
		d.Conclusion != adminapi.ConclusionLikely ||
		d.Simulation.Intent != "differs" ||
		d.Attribution != adminapi.AttributionObserved ||
		d.Freshness.State != "current" ||
		d.Provenance.Provider != "not_used" ||
		d.Scope.Method != http.MethodGet ||
		d.Scope.Host != proposalHost ||
		d.Scope.Path != proposalPath ||
		(d.Scope.Listen != "" && d.Scope.Listen != proposalListen) ||
		d.Scope.RequestID == "" ||
		d.Scope.IntendedTarget != proposalAPITarget ||
		d.Target.Kind != "serving" ||
		d.Target.ServingVersion == "" ||
		d.Target.BootID == "" ||
		d.Target.Generation == 0 ||
		len(d.Evidence) != 4 {
		return false
	}

	var selected *adminapi.DiagnosisSelection
	var outcome *adminapi.DiagnosisEvidence
	var attempts []adminapi.DiagnosisAttempt
	var responders []string
	for i := range d.Evidence {
		ev := &d.Evidence[i]
		switch {
		case ev.Type == "simulated" && ev.Selected != nil:
			if selected != nil {
				return false
			}
			selected = ev.Selected
		case ev.Type == "observed" && ev.Fact == "outcome":
			if outcome != nil {
				return false
			}
			outcome = ev
		case ev.Type == "observed" && ev.Source == "access_log.tail" && ev.Fact == "attempt" && ev.Attempt != nil:
			attempts = append(attempts, *ev.Attempt)
		case ev.Type == "observed" && ev.Source == "access_log.tail" && ev.Fact == "responder":
			responders = append(responders, ev.Responder)
		}
	}
	return selected != nil &&
		selected.Listen == proposalListen &&
		selected.MatchType == "exact" &&
		selected.Match == proposalPath &&
		selected.Action == "proxy" &&
		selected.Target == proposalPortal &&
		outcome != nil &&
		outcome.Source == "access_log.tail" &&
		outcome.Method == http.MethodGet &&
		outcome.Host == "127.0.0.1" &&
		outcome.Path == proposalPath &&
		outcome.Status == http.StatusOK &&
		outcome.UpstreamReason == "" &&
		outcome.Generation == d.Target.Generation &&
		outcome.AttemptsTotal == 1 &&
		!outcome.AttemptsTruncated &&
		len(attempts) == 1 &&
		attempts[0].N == 1 &&
		attempts[0].Backend == "127.0.0.1:18082" &&
		attempts[0].Outcome == adminapi.AttemptOutcomeResponse &&
		attempts[0].Status == http.StatusOK &&
		len(responders) == 1 &&
		responders[0] == "127.0.0.1:18082"
}

func approvedS1SourceRoute(c *config.Config) bool {
	if c == nil {
		return false
	}
	loc, err := findLocation(c, routeTarget{
		Listen: proposalListen, ServerNames: []string{},
		MatchType: "exact", Path: proposalPath,
	})
	if err != nil {
		return false
	}
	expected := config.LocationConfig{
		Match:     config.MatchConfig{Type: "exact", Path: proposalPath},
		ProxyPass: proposalPortal,
	}
	return reflect.DeepEqual(*loc, expected)
}

func candidateSelectsS1Target(s *Server, execution patchBatchExecution, finding adminapi.Diagnosis) bool {
	if execution.CandidateConfig == nil || execution.CandidateEffective == nil {
		return false
	}
	live := server.LiveSnapshot{
		RawConfig: execution.CandidateConfig, EffectiveConfig: execution.CandidateEffective,
		Generation: finding.Target.Generation,
	}
	simulation, _ := s.simulateServing(live, finding.Scope)
	selected := simulation.Selected
	return selected != nil &&
		selected.Listen == proposalListen &&
		selected.MatchType == "prefix" &&
		selected.Match == proposalPath &&
		selected.Action == "proxy" &&
		selected.Target == proposalAPITarget &&
		simulation.Problem == ""
}

func proposalAuthority(status ConfigAuthorityStatus) adminapi.ProposalAuthority {
	return adminapi.ProposalAuthority{
		Mode: status.Mode, Source: status.Source, State: status.ConfigState, Drift: status.Drift,
	}
}

func proposalHandoff(mode string) string {
	if mode == "file_owned" {
		return "File-owned: export the typed patch for source-control review. Jul did not write the file, apply, stage, or reload; use the normal source edit and jul plan/diff workflow."
	}
	return "Managed: hand the reviewed typed patch to the normal operator-owned workflow. This proposal did not apply, stage, or reload configuration."
}
