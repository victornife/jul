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
	"jul/internal/waf"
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
	start := s.liveSnapshot()
	authority := s.currentAuthority()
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
	if s.deps.TryPinServingPublication != nil {
		release := s.deps.TryPinServingPublication()
		if release == nil {
			writeAPIError(w, r, proposalStale("A publication is in progress; refresh the exact finding."))
			return
		}
		defer release()
	}
	end := s.liveSnapshot()
	if ev.WAF == nil || ev.WAF.EventID != req.EventID || ev.WAF.PolicyDigest != req.PolicyDigest ||
		ev.WAF.EvaluationScope == "" || ev.WAF.Historical || timeErr != nil ||
		at.After(now) || !expires.After(now) || s.currentAuth() != auth || s.diagnosisTarget(end) != req.Target ||
		start.ActivationID != end.ActivationID || s.currentAuthority() != authority {
		writeAPIError(w, r, proposalStale("The event lacks a current evaluation scope or its evidence changed."))
		return
	}
	out := adminapi.WAFEvaluationContext{
		Schema: adminapi.WAFEvaluationContextSchema, Target: req.Target, EventID: req.EventID,
		PolicyDigest: req.PolicyDigest, Scope: ev.WAF.EvaluationScope, ExpiresAt: adminapi.Timestamp(expires),
	}
	if policy := ev.WAF; policy.Mode == "block" && policy.Outcome == waf.OutcomeInterruptedRequest &&
		policy.Enforcement == "enforced" && policy.Decision == "policy_interruption" && policy.RuleBinding != "" &&
		!policy.OriginReached && policy.WouldInterrupt && policy.RouteID != "" && policy.Listen != "" &&
		len(policy.RouteID) <= 128 && end.RawConfig != nil &&
		end.ActivationID != 0 && !end.PublishedAt.IsZero() && !at.Before(end.PublishedAt) && s.deps.WAFDiagnosisPolicy != nil {
		installed := s.deps.WAFDiagnosisPolicy()
		if installed != nil && installed.Generation == end.Generation && len(installed.Overrides) <= maxDiagnosisWAFOverrides {
			scope, listen, summary := wafVerificationPolicy(end, installed, policy.RouteID)
			routeBinding := wafVerificationRouteBinding(end.EffectiveConfig, policy.RouteID, s.deps.EffectiveVersions)
			if (scope == "global") == (out.Scope == "global") && summary != nil &&
				listen == policy.Listen && summary.PolicyDigest == policy.PolicyDigest && summary.AssetSet != "" && routeBinding != "" {
				out.Before = &adminapi.WAFVerificationBefore{
					Activation: end.ActivationID, Authority: authority.Mode,
					RouteID: policy.RouteID, Listen: policy.Listen, RawVersion: s.deps.EffectiveVersions.Config(end.RawConfig),
					RouteBinding: routeBinding, RuleBinding: policy.RuleBinding,
					ExternalDigest: summary.ExternalDigest, AssetState: summary.AssetState, AssetSet: summary.AssetSet,
					Outcome: policy.Outcome, Status: policy.ClientStatus,
				}
			}
		}
	}
	binding, err := out.BindingBytes()
	if err != nil {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeOperationFailed, "Cannot encode the WAF evaluation binding."))
		return
	}
	out.Binding = s.deps.EffectiveVersions.Digest(adminapi.WAFEvaluationBindingDomain, binding)
	if out.Before != nil {
		expected, err := out.BeforeBindingBytes()
		if err != nil {
			writeAPIError(w, r, adminapi.Errorf(adminapi.CodeOperationFailed, "Cannot encode the original policy binding."))
			return
		}
		out.BeforeBinding = s.deps.EffectiveVersions.Digest(adminapi.WAFBeforeBindingDomain, expected)
	}
	if ctx.Err() != nil || s.currentAuth() != auth || s.diagnosisTarget(s.liveSnapshot()) != req.Target {
		writeAPIError(w, r, proposalStale("The target or authorization changed before exporting."))
		return
	}
	writeAPIJSON(w, http.StatusOK, out)
}
