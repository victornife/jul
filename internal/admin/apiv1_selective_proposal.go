// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"jul/internal/adminapi"
	"jul/internal/backendtls"
	"jul/internal/rbac"
	"jul/internal/redact"
	"jul/internal/server"
)

const (
	proposalEvidenceLifetime = 2 * time.Minute
	proposalDisclosureBytes  = 64 << 10
	sharingBackendChanged    = "entry target or upstream backend configuration changed"
)

func proposalNeedsSharingAck(recipe string) bool {
	return recipe == adminapi.ProposalRouteTarget || recipe == adminapi.ProposalBackendTLSName ||
		recipe == adminapi.ProposalGRPCUnaryMapping || recipe == adminapi.ProposalPluginRevision
}

type nativeProposalPatch struct {
	ops   []patchRequest
	trace *ApplyRequestContext
	state MutationBaseline
	plan  patchBatchExecution
}

func (s *Server) reviewSelectiveProposal(r *http.Request, req adminapi.RouteCorrectionProposalRequest, native *nativeProposalPatch) (routeCorrectionProposalResponse, *adminapi.Error) {
	var out routeCorrectionProposalResponse
	auth := s.requestAdminSnapshot(r)
	for _, p := range []rbac.Permission{rbac.StatusRead, rbac.ObservabilityRead, rbac.ConfigWrite, rbac.ConfigRaw} {
		if !callerHas(r, p) {
			return out, adminapi.New(adminapi.CodeForbidden).WithDetails(adminapi.Details{RequiredPermission: string(p)})
		}
	}
	if s.currentAuth() != auth {
		return out, proposalStale("Authorization changed; reauthenticate.")
	}
	args := *req.Selective
	switch {
	case req.Action == adminapi.RouteCorrectionProposalReview:
		if args.ReviewID != "" || req.BaseVersion != "" || req.Authority != nil {
			return out, adminapi.Errorf(adminapi.CodeInvalidRequest, "Start a new review without an existing review binding.")
		}
	case req.Action == adminapi.RouteCorrectionProposalExport ||
		req.Action == adminapi.ProposalNativeReview && args.Recipe == adminapi.ProposalRouteTarget:
		if len(args.ReviewID) != len("prv2_")+64 || !strings.HasPrefix(args.ReviewID, "prv2_") ||
			req.BaseVersion == "" || req.Authority == nil {
			return out, adminapi.Errorf(adminapi.CodeInvalidRequest, "Supply the saved review ID, base version and authority.")
		}
	default:
		return out, adminapi.Errorf(adminapi.CodeInvalidRequest, "Unsupported proposal action.")
	}
	diagnoseReq, scope, msg := selectiveDiagnosisRequest(req.Finding, args)
	if msg != "" {
		return out, adminapi.Errorf(adminapi.CodeInvalidRequest, "%s", msg)
	}
	now := time.Now()
	identity := proposalDigest(struct{ Principal, Generation string }{s.callerPrincipal(r), auth.gen})
	args.ReviewID = ""
	intent := proposalDigest(args)
	var reviewed proposalReview
	if req.Action != adminapi.RouteCorrectionProposalReview {
		var ok bool
		reviewed, ok = s.proposalReviews.get(now, req.Selective.ReviewID)
		if !ok || reviewed.identity != identity || reviewed.intent != intent {
			return out, proposalStale("The review expired, changed, or belongs to another principal.")
		}
	}
	if s.deps.ReadConfigRaw == nil {
		return out, adminapi.Errorf(adminapi.CodeNotImplemented, "The authoritative configuration source is unavailable.")
	}

	ctx, cancel := context.WithTimeout(r.Context(), diagnoseBudget)
	defer cancel()
	live := s.liveSnapshot()
	target := s.diagnosisTarget(live)
	if live.RawConfig == nil || live.EffectiveConfig == nil || target != req.Finding.Target {
		return out, proposalStale("The reviewed serving target is no longer current.")
	}
	if reviewed != (proposalReview{}) && reviewed.target != proposalDigest(target) {
		return out, proposalStale("The review belongs to a different serving target.")
	}
	if s.currentAuth() != auth {
		return out, proposalStale("Authorization changed; reauthenticate.")
	}
	status := s.currentAuthority()
	if apiErr := proposalAuthorityError(status); apiErr != nil {
		return out, apiErr
	}
	authority := proposalAuthority(status)
	if req.Authority != nil && *req.Authority != authority {
		return out, proposalStale("Configuration authority changed.")
	}
	if s.currentAuth() != auth {
		return out, proposalStale("Authorization changed; reauthenticate.")
	}
	state, err := s.currentWriteState(true)
	if err != nil {
		return out, adminapi.Errorf(adminapi.CodeOperationFailed, "Cannot read the authoritative configuration. Inspect native configuration status.")
	}
	source := proposalSourceDigest(state, authority)
	if req.BaseVersion != "" && (req.BaseVersion != state.Version || reviewed.source != source) {
		return out, proposalVersionConflict(req.BaseVersion, state.Version)
	}
	if !proposalConfigEqual(state.Config, live.RawConfig) {
		return out, adminapi.Errorf(adminapi.CodeDriftDetected, "The authoritative source and serving configuration disagree. Reconcile them before proposing a correction.")
	}
	if s.currentAuth() != auth {
		return out, proposalStale("Authorization changed; reauthenticate.")
	}
	fresh, _, err := s.diagnose(ctx, r, scope, diagnoseReq)
	if err != nil || ctx.Err() != nil {
		return out, adminapi.Errorf(adminapi.CodeOperationTimeout, "Could not revalidate Diagnose within the proposal budget. Run Diagnose again.")
	}
	observed, expires, ok := proposalEvidence(fresh, args, time.Now())
	prior, priorExpiry, priorOK := proposalEvidence(req.Finding, args, time.Now())
	if !ok || !priorOK || fresh.Code != req.Finding.Code || proposalDigest(observed) != proposalDigest(prior) || fresh.Target != target || fresh.Scope != scope {
		return out, proposalStale("The decisive request or probe evidence is missing, changed, or no longer current.")
	}
	if s.currentAuth() != auth {
		return out, proposalStale("Authorization changed; reauthenticate.")
	}
	var recipe proposalRecipe
	var apiErr *adminapi.Error
	if args.Recipe == adminapi.ProposalPluginRevision {
		recipe, apiErr = s.derivePluginRevision(ctx, r, state.Config, live, observed[0], args.Intent.PluginRevision)
	} else {
		recipe, apiErr = s.deriveProposal(state, live, fresh, args)
	}
	if apiErr != nil {
		if reviewed != (proposalReview{}) {
			return out, proposalStale(apiErr.Message)
		}
		return out, apiErr
	}
	if native != nil && (len(native.ops) != 1 || !reflect.DeepEqual(native.ops[0], recipe.op)) {
		return out, proposalStale("The native patch differs from the reviewed operation.")
	}
	if args.Recipe == adminapi.ProposalGRPCUnaryMapping {
		if apiErr := s.checkGRPCMapping(ctx, r, live, recipe); apiErr != nil {
			return out, apiErr
		}
	}
	var poolEvidence []adminapi.DiagnosisEvidence
	if recipe.targetPool != nil {
		poolEvidence, apiErr = s.checkProposalPool(ctx, r, auth, *recipe.targetPool)
		if apiErr != nil {
			return out, apiErr
		}
	}
	if s.currentAuth() != auth || s.diagnosisTarget(s.liveSnapshot()) != target {
		return out, proposalStale("Serving or authorization changed before native preview.")
	}
	trace := &ApplyRequestContext{}
	if native != nil && native.trace != nil {
		trace = native.trace
	}
	_, plan, err := s.executePatchAgainstSource(ctx, trace, state, state.Version, []patchRequest{recipe.op})
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
			return out, adminapi.Errorf(adminapi.CodeOperationTimeout, "Native preview did not complete within the proposal budget. Run Diagnose again.")
		}
		return out, adminapi.Errorf(adminapi.CodeValidationFailed, "The native preview rejected the proposed candidate. Inspect the change in native configuration review.")
	}
	if trace.LiveGeneration != target.Generation || trace.LiveVersion != live.EffectiveVersion || trace.AuthGeneration != auth.gen ||
		s.currentAuth() != auth || s.diagnosisTarget(s.liveSnapshot()) != target {
		return out, proposalStale("Serving or authorization changed during the native preview.")
	}
	if !s.proposalScopeMatches(state, live, plan, recipe, fresh, args) {
		if reviewed != (proposalReview{}) {
			return out, proposalStale("The native candidate no longer matches the reviewed edit.")
		}
		return out, adminapi.Errorf(adminapi.CodeValidationFailed, "The native preview is invalid or does not change exactly the disclosed field. Inspect the native diff; nothing was exported.")
	}
	assessment := s.patchPreviewResponseForRequest(r, plan)
	if !proposalAssessmentAllowed(assessment, recipe, args.Recipe) {
		if reviewed != (proposalReview{}) {
			return out, proposalStale("The native preview now has a different or undisclosable assessment.")
		}
		return out, adminapi.Errorf(adminapi.CodeValidationFailed, "Native preview has a separate sharing, trust, cache or lifecycle decision, or an undisclosable diff. Inspect the native plan; nothing was exported.")
	}

	if s.currentAuth() != auth {
		return out, proposalStale("Authorization changed; reauthenticate.")
	}
	current, err := s.currentWriteState(true)
	if err != nil {
		return out, adminapi.Errorf(adminapi.CodeOperationFailed, "Cannot recheck the authoritative source. Inspect native configuration status.")
	}
	if current.Digest != state.Digest || current.Version != state.Version {
		return out, proposalVersionConflict(state.Version, current.Version)
	}
	statusAfter := s.currentAuthorityForConfig(current.Config)
	if apiErr := proposalAuthorityError(statusAfter); apiErr != nil {
		return out, apiErr
	}
	if proposalAuthority(statusAfter) != authority {
		return out, proposalStale("Configuration authority changed during review.")
	}
	if s.currentAuth() != auth || s.diagnosisTarget(s.liveSnapshot()) != target {
		return out, proposalStale("Serving or authorization changed during the source recheck.")
	}
	currentEvidence, _, err := s.diagnose(ctx, r, scope, diagnoseReq)
	confirmed, _, ok := proposalEvidence(currentEvidence, args, time.Now())
	if err != nil || !ok || currentEvidence.Target != target || currentEvidence.Scope != scope ||
		currentEvidence.Code != fresh.Code || proposalDigest(confirmed) != proposalDigest(observed) {
		return out, proposalStale("Decisive evidence changed during the native preview.")
	}
	if recipe.targetPool != nil {
		currentPool, apiErr := s.checkProposalPool(ctx, r, auth, *recipe.targetPool)
		if apiErr != nil {
			return out, apiErr
		}
		if proposalDigest(proposalPoolIdentity(currentPool)) != proposalDigest(proposalPoolIdentity(poolEvidence)) {
			return out, proposalStale("The destination pool's eligible membership changed during review.")
		}
		poolEvidence = currentPool
	}
	expires = minTime(minTime(expires, priorExpiry), now.Add(proposalReviewLifetime)).Truncate(time.Second)
	binding := proposalReview{
		identity: identity, source: source, target: proposalDigest(target), intent: intent,
		evidence: proposalDigest(struct {
			Scope adminapi.DiagnosisScope
			Code  string
			Facts []adminapi.DiagnosisEvidence
			Pool  []string
		}{scope, fresh.Code, observed, proposalPoolIdentity(poolEvidence)}),
		assessment: proposalDigest(struct {
			Assessment patchPreviewResponse
			Operation  patchRequest
			Edit       adminapi.ProposalEdit
			Consumers  []adminapi.ProposalRouteConsumer
		}{proposalStableAssessment(assessment), recipe.op, recipe.edit, recipe.consumer}),
		expires: expires,
	}
	id := req.Selective.ReviewID
	if id != "" {
		binding.expires = reviewed.expires
		if binding != reviewed {
			return out, proposalStale("The reviewed evidence or native assessment changed.")
		}
	}
	if ctx.Err() != nil || s.currentAuth() != auth || s.diagnosisTarget(s.liveSnapshot()) != target || !binding.expires.After(time.Now()) {
		return out, proposalStale("Serving, authorization, or the evidence window changed before release.")
	}
	// The final evidence reads can race with an external edit that does not
	// change the serving generation. Fence the raw bytes, not just that target.
	releaseAuthority := s.currentAuthorityForConfig(state.Config)
	if s.currentAuth() != auth {
		return out, proposalStale("Authorization changed; reauthenticate.")
	}
	raw, err := s.deps.ReadConfigRaw()
	if err != nil {
		return out, adminapi.Errorf(adminapi.CodeOperationFailed, "Cannot recheck the authoritative source. Inspect native configuration status.")
	}
	if sha256.Sum256(raw) != state.Digest {
		return out, proposalVersionConflict(state.Version, managedCanonicalVersion(raw))
	}
	if apiErr := proposalAuthorityError(releaseAuthority); apiErr != nil {
		return out, apiErr
	}
	if proposalAuthority(releaseAuthority) != authority {
		return out, proposalStale("Configuration authority changed during the evidence recheck.")
	}
	if args.Recipe == adminapi.ProposalBackendTLSName && !proposalBackendTLSCurrent(live, recipe.edit.Resource) {
		return out, proposalStale("The backend TLS trust material changed during review.")
	}
	if args.Recipe == adminapi.ProposalGRPCUnaryMapping {
		if apiErr := s.checkGRPCMapping(ctx, r, live, recipe); apiErr != nil {
			return out, apiErr
		}
	}
	if ctx.Err() != nil || s.currentAuth() != auth || s.diagnosisTarget(s.liveSnapshot()) != target || !binding.expires.After(time.Now()) {
		return out, proposalStale("Serving, authorization, or the evidence window changed before release.")
	}
	if id == "" {
		id, err = s.proposalReviews.put(time.Now(), binding)
		if errors.Is(err, errProposalReviewFull) {
			return out, adminapi.Errorf(adminapi.CodeRateLimited, "The active proposal review limit was reached. Retry after existing reviews expire.")
		}
		if err != nil {
			return out, adminapi.Errorf(adminapi.CodeOperationFailed, "Could not bind the proposal review. Run Diagnose again.")
		}
	}
	out = routeCorrectionProposalResponse{
		Schema: adminapi.SelectiveProposalSchema, Action: req.Action, State: "reviewed",
		FindingCode: fresh.Code, RequestID: scope.RequestID, Target: target,
		Authority: authority, BaseVersion: state.Version, Assessment: assessment, Handoff: proposalHandoff(authority.Mode),
		Selective: &adminapi.SelectiveProposalReview{
			Recipe: args.Recipe, Intent: args.Intent, ReviewID: id, Edit: recipe.edit,
			Evidence:          append(proposalDisplayEvidence(fresh, args, observed), poolEvidence...),
			EvidenceExpiresAt: adminapi.Timestamp(binding.expires), Verification: recipe.verify,
			Recovery: proposalRecovery(authority.Mode), RouteConsumers: recipe.consumer,
		},
	}
	if args.Recipe == adminapi.ProposalRouteTarget {
		out.Handoff = "Native sharing review required. This is not an apply payload. Revalidate at native review; compare the exact candidate and warning, and use the separately authorized publication workflow. Old-target exchanges retire by default."
		if req.Action != adminapi.RouteCorrectionProposalReview {
			out.State = "exported"
			if req.Action == adminapi.ProposalNativeReview {
				out.State = "native_reviewed"
			}
			delta := assessment.Sharing.Entries[0]
			out.NativeIntent = &adminapi.NativeSharingIntent{
				Schema: adminapi.NativeSharingIntentSchema, RouteID: recipe.edit.Resource, Pool: args.Intent.Pool,
				BaseVersion: state.Version, Authority: authority, Target: target, EvidenceExpiry: out.Selective.EvidenceExpiresAt,
				ReviewID: id, Warning: delta.Reasons[0], RetirementBound: delta.RetirementBound,
			}
		}
	} else if req.Action == adminapi.RouteCorrectionProposalExport {
		out.State, out.Patch = "exported", selectivePatch(recipe.op)
	}
	if args.Recipe == adminapi.ProposalBackendTLSName {
		out.Handoff += " Review the native trust and audience warning; retire old exchanges rather than keeping them open."
	}
	if args.Recipe == adminapi.ProposalGRPCUnaryMapping {
		out.Handoff += " Review the pinned descriptor and native audience warning; retire old exchanges rather than keeping them open."
	}
	if native != nil {
		native.state, native.plan = state, plan
		if proposalNeedsSharingAck(args.Recipe) {
			out.Assessment.ProposalSharingAcknowledgement = fmt.Sprintf("psa1_%x", proposalDigest(struct {
				ReviewID   string
				Assessment [sha256.Size]byte
			}{id, binding.assessment}))
		}
	}
	return out, nil
}

func selectiveDiagnosisRequest(f adminapi.Diagnosis, args adminapi.SelectiveProposal) (adminapi.DiagnoseRequest, adminapi.DiagnosisScope, string) {
	var empty adminapi.DiagnosisScope
	if f.Schema != adminapi.DiagnosisSchemaV1 || f.Target.Kind != "serving" || f.Target.Generation == 0 ||
		f.Target.BootID == "" || f.Target.ServingVersion == "" || len(f.Evidence) > maxDiagnosisPoolMembers+1 {
		return adminapi.DiagnoseRequest{}, empty, "Supply a bounded jul.diagnosis.v1 finding for one serving target."
	}
	in := args.Intent
	if !proposalText(in.OwnerReference, 128) ||
		strings.Trim(in.OwnerReference, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.:/@ ") != "" {
		return adminapi.DiagnoseRequest{}, empty, "Supply a short operator-confirmed policy-owner or approval reference; do not include credentials."
	}
	fs := f.Scope
	req := adminapi.DiagnoseRequest{
		Question: fs.Question, Method: fs.Method, Scheme: fs.Scheme, Host: fs.Host, Path: fs.Path,
		Listen: fs.Listen, RequestID: fs.RequestID, IntendedTarget: fs.IntendedTarget,
		Pool: fs.Pool, PoolScheme: fs.PoolScheme, Target: &f.Target,
	}
	scope, msg := normalizeDiagnoseScope(req)
	if msg != "" || scope != fs {
		return req, scope, "Supply the original normalized scope from Diagnose."
	}
	if args.Recipe != adminapi.ProposalBackendTLSName && in.ServerName != "" {
		return req, scope, "A server name is accepted only for a backend TLS hostname review."
	}
	if args.Recipe != adminapi.ProposalGRPCUnaryMapping && in.RPC != "" {
		return req, scope, "An RPC name is accepted only for a gRPC unary mapping review."
	}
	if args.Recipe != adminapi.ProposalPluginRevision && in.PluginRevision != (adminapi.PluginRevisionIntent{}) {
		return req, scope, "A staged module revision is accepted only for a WASM revision review."
	}
	switch args.Recipe {
	case adminapi.ProposalPluginRevision:
		if scope.Question != "" || scope.RequestID == "" || scope.IntendedTarget != "" ||
			in.PluginRevision == (adminapi.PluginRevisionIntent{}) || in.Pool != "" || in.Member != "" || in.ReadinessPath != "" || in.Rate != 0 {
			return req, scope, "Supply an exact WASM request diagnosis and the approved History ID, digest and staged filename."
		}
	case adminapi.ProposalGRPCUnaryMapping:
		if scope.Question != adminapi.DiagnosisQuestionGRPC || !proposalPathLiteral(scope.Path) ||
			!proposalRPC(in.RPC) || in.Pool != "" || in.Member != "" || in.ReadinessPath != "" || in.Rate != 0 {
			return req, scope, "Diagnose the exact transcoded request and supply only the owner-confirmed replacement RPC."
		}
	case adminapi.ProposalBackendTLSName:
		if scope.Question != "" || scope.RequestID == "" || in.Pool != "" || in.ReadinessPath != "" || in.Rate != 0 ||
			!proposalText(in.Member, 261) || !proposalTLSName(in.ServerName) {
			return req, scope, "Diagnose the exact failed request and supply its backend address and a concrete owner-confirmed server name."
		}
	case adminapi.ProposalRouteTarget:
		_, poolError := normalizeDiagnoseScope(adminapi.DiagnoseRequest{Question: adminapi.DiagnosisQuestionUpstream, Pool: in.Pool})
		if scope.Question != "" || in.Pool != strings.TrimSpace(in.Pool) || poolError != "" ||
			in.Member != "" || in.ReadinessPath != "" || in.Rate != 0 ||
			scope.IntendedTarget != in.Pool && scope.IntendedTarget != "http://"+in.Pool && scope.IntendedTarget != "https://"+in.Pool {
			return req, scope, "Diagnose the observed route using the same intended pool, then supply only that configured pool and its owner reference."
		}
	case adminapi.ProposalHealthPath:
		if scope.Question != adminapi.DiagnosisQuestionUpstream || scope.RequestID != "" ||
			in.Pool != "" || !proposalText(in.Member, 261) || !proposalPathLiteral(in.ReadinessPath) || in.Rate != 0 {
			return req, scope, "Diagnose the pool without a request ID and supply its exact member and an owner-confirmed literal readiness path."
		}
	case adminapi.ProposalRouteRate:
		if scope.Question != adminapi.DiagnosisQuestionTraffic || in.Pool != "" || in.Member != "" || in.ReadinessPath != "" || in.Rate <= 0 {
			return req, scope, "Diagnose a local route rate decision and supply a positive owner-confirmed sustained rate."
		}
	default:
		return req, scope, "Unsupported proposal recipe."
	}
	return req, scope, ""
}

func proposalEvidence(f adminapi.Diagnosis, args adminapi.SelectiveProposal, now time.Time) ([]adminapi.DiagnosisEvidence, time.Time, bool) {
	if f.Freshness.State != "current" || f.Provenance.Producer != "jul" || f.Provenance.Provider != "not_used" {
		return nil, time.Time{}, false
	}
	switch args.Recipe {
	case adminapi.ProposalPluginRevision:
		return pluginRevisionEvidence(f, now)
	case adminapi.ProposalGRPCUnaryMapping:
		ev := grpcMappingEvidence(f)
		if ev != nil {
			if expires, ok := proposalRequestEvidenceExpiry(f, "grpc_outcome", now); ok {
				return []adminapi.DiagnosisEvidence{*ev}, expires, true
			}
		}
	case adminapi.ProposalBackendTLSName:
		if f.Code != adminapi.DiagnosisUpstreamErrorObserved || f.Conclusion != adminapi.ConclusionObserved ||
			f.Attribution != adminapi.AttributionObserved {
			break
		}
		var outcome, attempt adminapi.DiagnosisEvidence
		for _, ev := range f.Evidence {
			if ev.Source != "access_log.tail" || ev.Type != "observed" {
				continue
			}
			switch ev.Fact {
			case "outcome":
				if outcome.Fact != "" {
					return nil, time.Time{}, false
				}
				outcome = ev
			case "attempt":
				if attempt.Fact != "" {
					return nil, time.Time{}, false
				}
				attempt = ev
			case "responder":
				return nil, time.Time{}, false
			}
		}
		if outcome.Status != http.StatusBadGateway || outcome.RouteID == "" || outcome.RequestID != f.Scope.RequestID ||
			outcome.Generation != f.Target.Generation || outcome.AttemptsTotal != 1 || outcome.AttemptsTruncated ||
			attempt.Attempt == nil || attempt.Attempt.N != 1 || attempt.Attempt.Status != 0 ||
			attempt.Attempt.Outcome != "upstream_tls_identity" || attempt.Attempt.TLSFailure != backendtls.FailureHostnameMismatch ||
			attempt.Attempt.Backend != args.Intent.Member {
			break
		}
		if expires, ok := proposalRequestEvidenceExpiry(f, "outcome", now); ok {
			return []adminapi.DiagnosisEvidence{outcome, attempt}, expires, true
		}
	case adminapi.ProposalRouteTarget:
		if f.Code != adminapi.DiagnosisRouteUnexpectedSelection || f.Conclusion != adminapi.ConclusionLikely ||
			f.Attribution != adminapi.AttributionObserved || f.Simulation.Intent != "differs" || proposalEvidenceRoute(f) == "" {
			break
		}
		if expires, ok := proposalRequestEvidenceExpiry(f, "outcome", now); ok {
			observed := make([]adminapi.DiagnosisEvidence, 0, 1)
			for _, ev := range f.Evidence {
				if ev.Type == "observed" && ev.Source == "access_log.tail" &&
					ev.Fact == "outcome" && ev.RouteID == proposalEvidenceRoute(f) &&
					ev.Generation == f.Target.Generation {
					stable := ev
					stable.Attempt = nil
					stable.AttemptsTotal = 0
					stable.AttemptsTruncated = false
					stable.Time = ""
					observed = append(observed, stable)
				}
			}
			if len(observed) != 1 {
				break
			}
			return observed, expires, true
		}
	case adminapi.ProposalRouteRate:
		if f.Code != adminapi.DiagnosisTrafficObserved || f.Conclusion != adminapi.ConclusionObserved || len(f.Evidence) != 1 ||
			proposalEvidenceRoute(f) == "" {
			break
		}
		ev := f.Evidence[0]
		if ev.Traffic == nil || !ev.Traffic.RoutePolicyBound || ev.Traffic.Control != "rate_limit" ||
			ev.Traffic.Decision != "allowed" && ev.Traffic.Decision != "refused" ||
			ev.Traffic.Decision == "allowed" && ev.Status == http.StatusTooManyRequests {
			break
		}
		if expires, ok := proposalRequestEvidenceExpiry(f, "", now); ok {
			return f.Evidence, expires, true
		}
	case adminapi.ProposalHealthPath:
		if f.Conclusion != adminapi.ConclusionObserved ||
			(f.Code != adminapi.DiagnosisUpstreamNoEligible && f.Code != adminapi.DiagnosisUpstreamEligible) {
			break
		}
		var pool *adminapi.DiagnosisPoolHealth
		var member adminapi.DiagnosisEvidence
		count := 0
		for _, ev := range f.Evidence {
			if ev.Type != "observed" || ev.Source != "upstream.pool" || ev.Generation != f.Target.Generation {
				return nil, time.Time{}, false
			}
			if ev.PoolHealth != nil {
				pool = ev.PoolHealth
			}
			if ev.MemberHealth != nil && ev.MemberHealth.Backend == args.Intent.Member {
				member, count = ev, count+1
			}
		}
		h := member.MemberHealth
		if count != 1 || pool == nil || pool.Dynamic || pool.Members != len(f.Evidence)-1 ||
			h.Active != "unhealthy" || !h.ProbePolicyBound || h.ProbePassed == nil || *h.ProbePassed || h.ProbeDirectFailures == 0 ||
			(h.ProbeHTTPStatus != http.StatusNotFound && h.ProbeHTTPStatus != http.StatusGone) {
			break
		}
		start, err := time.Parse(time.RFC3339Nano, h.ProbeDirectFailSince)
		probe, probeErr := time.Parse(time.RFC3339Nano, member.Time)
		activated, activatedErr := time.Parse(time.RFC3339Nano, f.Freshness.GenerationActivatedAt)
		// The probe timestamp is rendered at second precision; retain the exact
		// streak start in the evidence used to bind the review.
		if err != nil || probeErr != nil || activatedErr != nil || start.Before(activated) ||
			start.Truncate(time.Second).After(probe) || probe.After(now) {
			break
		}
		// Periodic probes may advance the sample and counter. A new outcome,
		// failure streak, member or policy still invalidates the review.
		stable := *h
		stable.ProbeDirectFailures = 0
		stable.ProbeDirectPasses = 0
		member.MemberHealth, member.Time = &stable, ""
		expires := probe.Add(proposalEvidenceLifetime)
		return []adminapi.DiagnosisEvidence{member}, expires, expires.After(now)
	}
	return nil, time.Time{}, false
}

func proposalRequestEvidenceExpiry(f adminapi.Diagnosis, fact string, now time.Time) (time.Time, bool) {
	for _, ev := range f.Evidence {
		if ev.Type != "observed" || ev.Source != "access_log.tail" || ev.Fact != fact ||
			ev.RouteID == "" || ev.Generation != f.Target.Generation || ev.RequestID != f.Scope.RequestID {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, ev.Time)
		expires := at.Add(proposalEvidenceLifetime)
		return expires, err == nil && !at.After(now) && expires.After(now)
	}
	return time.Time{}, false
}

func proposalDisplayEvidence(f adminapi.Diagnosis, args adminapi.SelectiveProposal, stable []adminapi.DiagnosisEvidence) []adminapi.DiagnosisEvidence {
	if args.Recipe == adminapi.ProposalHealthPath {
		for _, ev := range f.Evidence {
			if ev.MemberHealth != nil && ev.MemberHealth.Backend == args.Intent.Member {
				return []adminapi.DiagnosisEvidence{ev}
			}
		}
	}
	return slices.Clone(stable)
}

func (s *Server) checkProposalPool(ctx context.Context, r *http.Request, auth *authSnapshot, req adminapi.DiagnoseRequest) ([]adminapi.DiagnosisEvidence, *adminapi.Error) {
	if s.currentAuth() != auth {
		return nil, proposalStale("Authorization changed; reauthenticate.")
	}
	scope, msg := normalizeDiagnoseScope(req)
	if msg != "" {
		return nil, adminapi.Errorf(adminapi.CodeInvalidRequest, "%s", msg)
	}
	f, _, err := s.diagnose(ctx, r, scope, req)
	if err != nil || f.Code != adminapi.DiagnosisUpstreamEligible || f.Conclusion != adminapi.ConclusionObserved ||
		f.Freshness.State != "current" || f.Target != *req.Target || len(f.Evidence) < 2 ||
		f.Evidence[0].PoolHealth == nil || f.Evidence[0].PoolHealth.Dynamic || len(proposalPoolIdentity(f.Evidence)) == 0 {
		return nil, proposalStale("The intended pool lacks current eligible, identifiable membership. Check the named pool in Upstreams.")
	}
	return f.Evidence, nil
}

func proposalPoolIdentity(evidence []adminapi.DiagnosisEvidence) []string {
	var members []string
	for _, ev := range evidence {
		if h := ev.MemberHealth; h != nil && h.Eligible && proposalText(h.Backend, 261) && h.Backend != redact.Mask {
			members = append(members, strings.Join([]string{h.Backend, h.Active, h.Circuit, h.ProbeDirectPassSince}, "\x00"))
		}
	}
	slices.Sort(members)
	return members
}

func (s *Server) proposalScopeMatches(state MutationBaseline, live server.LiveSnapshot, p patchBatchExecution, recipe proposalRecipe, f adminapi.Diagnosis, req adminapi.SelectiveProposal) bool {
	if !p.Valid || len(p.OperationSummaries) != 1 || p.CandidateConfig == nil || p.CandidateEffective == nil {
		return false
	}
	id, after := recipe.edit.Resource, recipe.edit.After
	if req.Recipe != adminapi.ProposalHealthPath && req.Recipe != adminapi.ProposalPluginRevision {
		if p.OperationSummaries[0].ResourceID != id {
			return false
		}
		candidate, ok := proposalRouteOperation(p.CandidateConfig, id)
		if !ok || candidate.Listen != recipe.op.Listen || candidate.Path != recipe.op.Path ||
			candidate.MatchType != recipe.op.MatchType || !slices.Equal(candidate.ServerNames, recipe.op.ServerNames) {
			return false
		}
	}
	switch req.Recipe {
	case adminapi.ProposalPluginRevision:
		return pluginRevisionConfigMatches(state.Config, p.CandidateConfig, recipe.op.PluginRevision) &&
			pluginRevisionConfigMatches(live.EffectiveConfig, p.CandidateEffective, recipe.op.PluginRevision)
	case adminapi.ProposalRouteTarget:
		if !proposalOnlyRouteTarget(state.Config, p.CandidateConfig, id, after) ||
			!proposalOnlyRouteTarget(live.EffectiveConfig, p.CandidateEffective, id, after) {
			return false
		}
		live.RawConfig, live.EffectiveConfig = p.CandidateConfig, p.CandidateEffective
		sim, _ := s.simulateServing(live, f.Scope)
		return sim.Selected != nil && sim.Selected.Action == "proxy" && sim.Selected.Target == after &&
			sim.Selected.Upstream == req.Intent.Pool && sim.Location != nil && routeID(sim.Location) == id
	case adminapi.ProposalHealthPath:
		return proposalOnlyHealthPath(state.Config, p.CandidateConfig, id, after) &&
			proposalOnlyHealthPath(live.EffectiveConfig, p.CandidateEffective, id, after)
	case adminapi.ProposalRouteRate:
		return proposalOnlyRouteRate(state.Config, p.CandidateConfig, id, req.Intent.Rate) &&
			proposalOnlyRouteRate(live.EffectiveConfig, p.CandidateEffective, id, req.Intent.Rate)
	case adminapi.ProposalBackendTLSName:
		return proposalOnlyBackendTLSName(state.Config, p.CandidateConfig, id, after) &&
			proposalOnlyBackendTLSName(live.EffectiveConfig, p.CandidateEffective, id, after)
	case adminapi.ProposalGRPCUnaryMapping:
		return proposalOnlyGRPCMapping(state.Config, p.CandidateConfig, id, recipe.op.UnaryMapping) &&
			proposalOnlyGRPCMapping(live.EffectiveConfig, p.CandidateEffective, id, recipe.op.UnaryMapping)
	default:
		return false
	}
}

func proposalAssessmentAllowed(a patchPreviewResponse, recipe proposalRecipe, name string) bool {
	if !a.Valid || !a.Lifecycle.CanApplyHot || len(a.Lifecycle.Changes) == 0 || a.Diff.CacheCutover != nil ||
		len(a.Diff.Additions) != 0 || len(a.Diff.Removals) != 0 ||
		a.Sharing == nil || len(a.Sharing.IntentFindings) != 0 || a.Sharing.ProviderChecklistNotice != "" ||
		name != adminapi.ProposalPluginRevision && a.Sharing.FileBackedEntryCount != 0 {
		return false
	}
	switch name {
	case adminapi.ProposalRouteTarget:
		if len(a.Diff.Warnings) != 1 || a.Diff.Warnings[0] != recipe.warning {
			return false
		}
	default:
		if len(a.Diff.Warnings) != 0 {
			return false
		}
	}
	for _, e := range a.Diff.Explanations {
		if e.Kind == "information" || name == adminapi.ProposalRouteTarget && e.Code == "routing.target_retargeted" ||
			name == adminapi.ProposalBackendTLSName && e.Code == "tls.backend_trust_changed" {
			continue
		}
		return false
	}
	for _, change := range a.Lifecycle.Changes {
		if change.Effective != "hot_reload" || change.Ignored || change.Reserved ||
			name == adminapi.ProposalBackendTLSName && change.Path != "servers.*.locations.*.backend_tls.server_name" ||
			name == adminapi.ProposalPluginRevision && change.Path != "plugins.*.path" && change.Path != "plugins.*.sha256" ||
			name == adminapi.ProposalGRPCUnaryMapping && !strings.HasPrefix(change.Path, "servers.*.locations.*.grpc_transcode.unary_mapping.") {
			return false
		}
	}
	if name == adminapi.ProposalPluginRevision {
		if !pluginRevisionAssessmentMatches(a, recipe) {
			return false
		}
	} else {
		valueDiffs := 0
		for _, edit := range a.Diff.Modifications {
			if edit.Before == "" && edit.After == "" {
				continue
			}
			if edit.Before != recipe.edit.Before || edit.After != recipe.edit.After {
				return false
			}
			valueDiffs++
		}
		if valueDiffs != 1 {
			return false
		}
	}
	if proposalNeedsSharingAck(name) {
		if !a.Sharing.RequiresAcknowledgement || len(a.Sharing.AcknowledgementEntries) != 1 || len(a.Sharing.Entries) != 1 {
			return false
		}
		delta := a.Sharing.Entries[0]
		if delta.Class != AudienceDeltaUncertain || delta.Ref.RouteID != recipe.edit.Resource || len(delta.Reasons) != 1 ||
			delta.DeclaredModeWidened || !delta.RequiresAcknowledgement || !delta.TriggersRetirement ||
			delta.RetirementBound == "" || len(delta.IntentFindings) != 0 || delta.ProviderChecklistRequired {
			return false
		}
		if name == adminapi.ProposalRouteTarget && delta.AudienceReasonCode != SharingAudienceReasonRouteTarget ||
			name == adminapi.ProposalPluginRevision && (delta.AudienceReasonCode != "" || delta.Reasons[0] != "request plugin configuration changed") ||
			(name == adminapi.ProposalBackendTLSName || name == adminapi.ProposalGRPCUnaryMapping) &&
				(delta.AudienceReasonCode != "" || delta.Reasons[0] != sharingBackendChanged) {
			return false
		}
	} else if a.Sharing.RequiresAcknowledgement || len(a.Sharing.Entries) != 0 {
		return false
	}
	data, err := json.Marshal(a)
	return err == nil && len(data) <= proposalDisclosureBytes && !redact.Global().Overlaps(string(data))
}

func proposalStableAssessment(a patchPreviewResponse) patchPreviewResponse {
	report := *a.Sharing
	report.Entries = slices.Clone(report.Entries)
	for i := range report.Entries {
		report.Entries[i].OpenExchangesSnapshot = 0
	}
	a.Sharing, a.Diff.Sharing = &report, &report
	return a
}

func proposalDigest(v any) [sha256.Size]byte {
	// All callers pass closed wire structs made of JSON-native values.
	raw, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("unencodable proposal binding: %v", err))
	}
	return sha256.Sum256(raw)
}

func proposalSourceDigest(state MutationBaseline, authority adminapi.ProposalAuthority) [sha256.Size]byte {
	return proposalDigest(struct {
		Raw       [sha256.Size]byte
		Version   string
		Authority adminapi.ProposalAuthority
	}{state.Digest, state.Version, authority})
}

func proposalAuthorityError(status ConfigAuthorityStatus) *adminapi.Error {
	if status.Drift || status.DiskParseError != "" || strings.Contains(status.ConfigState, "drift") ||
		strings.Contains(status.ConfigState, "inconsistent") {
		return adminapi.Errorf(adminapi.CodeDriftDetected, "Resolve configuration drift or inconsistency before proposing a correction.")
	}
	if status.Mode != "managed" && status.Mode != "file_owned" {
		return adminapi.Errorf(adminapi.CodeOperationFailed, "Configuration authority is unavailable.")
	}
	return nil
}

func proposalStale(hint string) *adminapi.Error {
	return adminapi.Errorf(adminapi.CodeStaleEvidence, "%s Run Diagnose and review again.", hint)
}

func proposalVersionConflict(base, current string) *adminapi.Error {
	return adminapi.Errorf(adminapi.CodeStaleBaseVersion, "The authoritative source changed; run Diagnose and review again.").
		WithDetails(adminapi.Details{BaseVersion: base, CurrentVersion: current})
}

func proposalRecovery(mode string) string {
	if mode == "file_owned" {
		return "Have the source owner review, check and republish the exact prior source revision, then independently observe the pre-change behavior. Stop if the base moved."
	}
	return "Separately review the native History rollback diff and base, confirm with rollback authority, wait for terminal recovery, and independently observe the pre-change behavior."
}

func selectivePatch(op patchRequest) *adminapi.SelectivePatchOperation {
	if op.Op == pluginRevisionOperation {
		return &adminapi.SelectivePatchOperation{Op: op.Op, PluginRevision: op.PluginRevision}
	}
	if op.Op == grpcMappingOperation {
		return &adminapi.SelectivePatchOperation{Op: op.Op, Listen: op.Listen, ServerNames: &op.ServerNames,
			MatchType: op.MatchType, Path: op.Path, UnaryMapping: op.UnaryMapping}
	}
	if op.Op == "route_set_backend_tls_server_name" {
		return &adminapi.SelectivePatchOperation{Op: op.Op, Listen: op.Listen, ServerNames: &op.ServerNames,
			MatchType: op.MatchType, Path: op.Path, ServerName: op.ServerName}
	}
	if h := op.HealthCheck; h != nil {
		return &adminapi.SelectivePatchOperation{Op: op.Op, Upstream: op.Upstream, HealthCheck: &adminapi.ProposalHealthCheck{
			Enabled: h.Enabled, Type: h.Type, Path: h.Path, Host: h.Host, Interval: h.Interval, Timeout: h.Timeout,
			HealthyThreshold: h.HealthyThreshold, UnhealthyThreshold: h.UnhealthyThreshold, ExpectStatus: h.ExpectStatus,
		}}
	}
	p := op.RateLimit
	return &adminapi.SelectivePatchOperation{Op: op.Op, Listen: op.Listen, ServerNames: &op.ServerNames,
		MatchType: op.MatchType, Path: op.Path, RateLimit: &adminapi.ProposalRateLimit{
			Enabled: *p.Enabled, Rate: *p.Rate, Burst: *p.Burst, Key: *p.Key,
		}}
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
