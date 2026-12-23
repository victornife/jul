// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"net/http"
	"time"

	"jul/internal/adminapi"
	"jul/internal/rbac"
	"jul/internal/versionid"
)

func (s *Server) handleV1WAFEvaluationContext(w http.ResponseWriter, r *http.Request) {
	if !requireExternalMethod(w, r, http.MethodPost) {
		return
	}
	for _, p := range []rbac.Permission{rbac.StatusRead, rbac.ObservabilityRead, rbac.ConfigWrite} {
		if !callerHas(r, p) {
			writeAPIError(w, r, adminapi.New(adminapi.CodeForbidden).WithDetails(adminapi.Details{RequiredPermission: string(p)}))
			return
		}
	}
	var req adminapi.WAFEvaluationContextRequest
	if _, err := readV1JSON(w, r, &req); err != nil {
		writeAPIError(w, r, err)
		return
	}
	if !req.OperatorBenign {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeInvalidRequest, "Explicitly classify this event as a suspected false positive before exporting."))
		return
	}
	if !s.deps.WAFCompiled {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeNotImplemented, "This build does not include WAF evaluation."))
		return
	}
	scope, msg := normalizeWAFDiagnosisScope(adminapi.DiagnosisScope{
		Question: adminapi.DiagnosisQuestionWAF, EventID: req.EventID,
	})
	_, hasPolicy := versionid.Parse(req.PolicyDigest)
	if msg != "" || !hasPolicy || req.Target.BootID == "" || req.Target.ServingVersion == "" || req.Target.Generation == 0 {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeInvalidRequest, "Supply an exact event ID, policy digest and complete serving target."))
		return
	}
	auth := s.requestAdminSnapshot(r)
	ctx, cancel := context.WithTimeout(r.Context(), diagnoseBudget)
	defer cancel()
	d, _, err := s.diagnose(ctx, r, scope, adminapi.DiagnoseRequest{Target: &req.Target})
	if ctx.Err() != nil || err != nil || d.Code == adminapi.DiagnosisLimitReached {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeOperationTimeout, "WAF evidence could not be revalidated within the diagnosis budget."))
		return
	}
	if d.Code != adminapi.DiagnosisWAFEventObserved || d.Target != req.Target || len(d.Evidence) != 1 {
		writeAPIError(w, r, proposalStale("The exact WAF event is no longer current and policy-bound."))
		return
	}
	ev := d.Evidence[0]
	at, timeErr := time.Parse(time.RFC3339Nano, ev.Time)
	expires := at.Add(proposalEvidenceLifetime)
	now := time.Now()
	if ev.WAF == nil || ev.WAF.EventID != req.EventID || ev.WAF.PolicyDigest != req.PolicyDigest ||
		ev.WAF.EvaluationScope == "" || ev.WAF.Historical || timeErr != nil ||
		at.After(now) || !expires.After(now) || s.currentAuth() != auth || s.diagnosisTarget(s.liveSnapshot()) != req.Target {
		writeAPIError(w, r, proposalStale("The event lacks a current evaluation scope or its evidence changed."))
		return
	}
	out := adminapi.WAFEvaluationContext{
		Schema: adminapi.WAFEvaluationContextSchema, Target: req.Target, EventID: req.EventID,
		PolicyDigest: req.PolicyDigest, Scope: ev.WAF.EvaluationScope, ExpiresAt: adminapi.Timestamp(expires),
	}
	binding, err := out.BindingBytes()
	if err != nil {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeOperationFailed, "Cannot encode the WAF evaluation binding."))
		return
	}
	out.Binding = s.deps.EffectiveVersions.Digest(adminapi.WAFEvaluationBindingDomain, binding)
	writeAPIJSON(w, http.StatusOK, out)
}
