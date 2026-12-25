// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/diagnose"
	"jul/internal/router"
	"jul/internal/server"
	"jul/internal/upstream"
	"jul/internal/versionid"
	"jul/internal/waf"
)

const wafVerificationExchangeReadBytes = waf.MaxVerificationExchanges * 768

func validateWAFVerification(req adminapi.WAFVerificationRequest) string {
	ids := make(map[string]bool, 3)
	for _, id := range []string{req.BenignObservation, req.ProtectionObservation, req.SiblingObservation} {
		if id == "" {
			continue
		}
		suffix, ok := strings.CutPrefix(id, "wob_")
		if !ok || !isWAFHexID(suffix) {
			return "live controls must use Jul-issued WAF observation IDs"
		}
		if ids[id] {
			return "benign, protection and sibling observations must be distinct"
		}
		ids[id] = true
	}
	if len(req.ApplyID) > 64 || len(req.PromotionApplyID) > 64 || len(req.SiblingRouteID) > 128 {
		return "a publication reference or sibling route ID exceeds its bound"
	}
	if !req.Recovery && (req.Assets != nil || req.PromotionApplyID != "") {
		return "asset proof and a previous promotion receipt apply to recovery only"
	}
	for _, status := range []int{req.ExpectedBenignStatus, req.ExpectedSiblingStatus} {
		if status != 0 && (status < 200 || status >= 400) {
			return "expected successful responses must be 2xx or 3xx"
		}
	}
	return ""
}

func (s *Server) readWAFVerification(ctx context.Context, r *http.Request, live server.LiveSnapshot, d adminapi.Diagnosis,
	req adminapi.WAFVerificationRequest, authorized func() bool,
) adminapi.Diagnosis {
	if !s.deps.WAFCompiled {
		d.Code, d.Summary = adminapi.DiagnosisWAFUnavailable, "This build does not include WAF inspection."
		return d
	}
	authority := s.currentAuthority()
	v := &adminapi.DiagnosisWAFVerification{
		State: "unverified", Authority: authority.Mode, Activation: live.ActivationID,
		Evaluation: "unavailable", Publication: "not_checked", Policy: "not_checked", Assets: "not_required",
		Benign: "not_checked", Protection: "not_checked", Sibling: "not_checked",
		Capacity: waf.MaxVerificationExchanges, TTLSeconds: int(waf.VerificationExchangeTTL.Seconds()),
	}
	if req.Recovery {
		v.Assets = "not_checked"
		v.PriorPolicy = "not_checked"
	}
	d.WAFVerification = v
	d.Code, d.Summary = "waf.verification_incomplete", "WAF verification is incomplete. Check the separate review, publication, policy, and traffic postconditions."
	d.Limitations = []string{
		"Observations are per-boot and retained in a separate 64-exchange ring for up to two minutes. Missing evidence may have been evicted.",
		"A bound proxy response identifies the configured logical origin, not physical DNS targets, response-body delivery or what happened outside Jul. Confirm at the origin separately.",
		"This read does not send traffic, evaluate fixtures, or publish configuration. Recovery streams the restored policy's recorded assets within the record and time limits, at most 16 MiB plus one growth probe byte per file. Those filesystem reads are not counted in provenance.bytes_read.",
		"Control bindings compare method, HTTP version, authority, request target, bounded headers and supported complete bodies at WAF, not peer identity or generated correlation IDs. Sibling selection is the operator's independent control.",
	}
	d.NextCheck = adminapi.DiagnosisNextCheck{
		Confirm: "Export the benign interruption context and run the native evaluator to produce a signed review.",
		Docs:    "docs/waf.md#verify-a-policy-change-and-exact-recovery",
		Jul:     []adminapi.DiagnosisNativeCheck{{CLI: "jul waf evaluate --help", Permission: "local operator with the protected node version key", Purpose: "Review operator-authored synthetic fixtures against the exact baseline."}},
	}
	now := time.Now().UTC()
	review := req.Review
	versions := s.deps.EffectiveVersions
	if review == nil || versions == nil {
		return d
	}
	if !review.Valid(versions) || review.Context.Before == nil {
		v.Evaluation = "invalid_review"
		return d
	}
	before := review.Context.Before
	evaluated, evalErr := time.Parse(time.RFC3339Nano, review.EvaluatedAt)
	expires, expErr := time.Parse(time.RFC3339Nano, review.ExpiresAt)
	if evalErr != nil || expErr != nil || evaluated.After(now) || !expires.After(now) ||
		expires.Sub(evaluated) != adminapi.WAFReviewLifetime || review.Context.Target.BootID != d.Target.BootID {
		v.Evaluation, d.Freshness.State = "stale_review", "stale"
		return d
	}
	v.Evaluation = review.Evaluation
	if v.Evaluation != "verified" {
		return d
	}
	if review.BenignControl == "" || review.ProtectionControl == "" || review.BenignControl == review.ProtectionControl ||
		review.RestoredBenignControl == review.ProtectionControl {
		v.Evaluation = "control_binding_unavailable"
		return d
	}
	if before.RuleBinding == "" {
		v.Evaluation = "incident_rule_unavailable"
		return d
	}
	if authority.Mode != before.Authority {
		v.Publication = "authority_changed"
		return d
	}
	d.NextCheck.Confirm = "Use the separately authorized native publication workflow, then capture fresh traffic on the installed activation."
	if authority.IsFileOwned() {
		d.NextCheck.Jul = []adminapi.DiagnosisNativeCheck{{
			CLI: "jul diagnose --question waf_verify --waf-verification-file VERIFY_JSON", API: "POST /api/v1/diagnose",
			Permission: "status:read and observability:read", Purpose: "Read the current activation after the file owner's reload, then supply it with fresh controls.",
		}}
	} else {
		d.NextCheck.Jul = []adminapi.DiagnosisNativeCheck{{CLI: "jul diagnose --question reload --apply-id APPLY_ID", API: "POST /api/v1/diagnose", Permission: "status:read", Purpose: "Check the terminal native apply or rollback receipt."}}
	}
	wantVersion, wantRaw := review.CandidateVersion, review.CandidateRaw
	wantPolicy, wantExternal := review.CandidatePolicy, review.CandidateExternal
	wantAssetState, wantAssetSet := review.CandidateAssetState, review.CandidateAssetSet
	wantScope := "global"
	if review.Context.Scope != "global" {
		wantScope = "override"
	}
	if req.Recovery {
		wantVersion, wantRaw = review.Context.Target.ServingVersion, before.RawVersion
		wantPolicy, wantExternal = review.Context.PolicyDigest, before.ExternalDigest
		wantAssetState, wantAssetSet = before.AssetState, before.AssetSet
	}

	if ctx.Err() != nil || !authorized() {
		return d
	}
	v.Publication = s.wafVerificationPublication(ctx, r, live, &d, req, authority, wantVersion)
	if v.Publication == "confirmed" {
		at := live.PublishedAt
		if req.Recovery {
			at = live.PreviousPublication.At
		}
		if !at.After(evaluated) {
			v.Publication = "publication_precedes_review"
		}
	}
	if live.RawConfig == nil || s.deps.WAFDiagnosisPolicy == nil {
		v.Policy = "unavailable"
		return d
	}
	if ctx.Err() != nil || !authorized() {
		return d
	}
	d.Provenance.EvidenceReads++
	installed := s.deps.WAFDiagnosisPolicy()
	if installed == nil || installed.Generation != d.Target.Generation {
		v.Policy = "unavailable"
		return d
	}
	lookup := func(routeID string) wafVerificationRouteScope {
		d.Provenance.RecordsRead++
		d.Provenance.BytesRead += diagnosisWAFOverrideBytes
		return wafVerificationScope(live.EffectiveConfig, installed, routeID)
	}
	affected := lookup(before.RouteID)
	policy := affected.policy
	switch {
	case affected.listen != before.Listen, affected.scope != wantScope, before.RouteBinding == "",
		affected.binding(versions) != before.RouteBinding:
		v.Policy = "scope_changed"
	case policy == nil:
		v.Policy = "uninstalled"
	case policy.Mode != "block":
		v.Policy = "mode_changed"
	case policy.PolicyDigest != wantPolicy, policy.ExternalDigest != wantExternal:
		v.Policy = "identity_changed"
	case wantAssetSet == "", policy.AssetSet == "":
		v.Policy = "asset_provenance_unavailable"
	case policy.AssetSet != wantAssetSet, policy.AssetState != wantAssetState:
		v.Policy = "asset_scope_changed"
	case d.Target.ServingVersion != wantVersion, versions.Config(live.RawConfig) != wantRaw:
		v.Policy = "configuration_changed"
	default:
		v.Policy = "matched"
	}
	if v.Policy != "matched" || v.Publication != "confirmed" {
		return d
	}
	var siblingScope wafVerificationRouteScope
	if req.SiblingObservation != "" && req.SiblingRouteID != "" && req.SiblingRouteID != before.RouteID &&
		ctx.Err() == nil && authorized() {
		siblingScope = lookup(req.SiblingRouteID)
	}
	if req.Recovery {
		v.PriorPolicy = wafPreviousVerificationPolicy(live.PreviousPublication, *review)
		if v.PriorPolicy != "matched" {
			d.NextCheck.Confirm = "The immediately preceding native activation did not prove the reviewed candidate's installed policy and deployment assets. Keep the restored-state checks separate from exact recovery."
			return d
		}
		v.Assets = s.wafVerificationAssets(req, live, now)
		if v.Assets == "verified" {
			v.Assets = "asset_check_unavailable"
			if s.deps.WAFVerificationAssets != nil && ctx.Err() == nil && authorized() {
				// Leave room for the three independent observation lookups in the record budget.
				records := diagnose.MaxRecords - d.Provenance.RecordsRead - 3*waf.MaxVerificationExchanges
				state, checked := s.deps.WAFVerificationAssets(ctx, live.Generation, affected.scope, before.RouteID, records)
				v.Assets = state
				d.Provenance.EvidenceReads++
				d.Provenance.RecordsRead += checked
			}
		}
		if !verifiedWAFAssets(v.Assets) {
			d.NextCheck.Confirm = "Restore the original external assets and run native asset verification after publication."
			d.NextCheck.Jul = append(d.NextCheck.Jul, adminapi.DiagnosisNativeCheck{CLI: "jul waf verify-assets --help", Permission: "local operator with the protected manifest and node version key", Purpose: "Produce fresh, redacted proof of the original assets."})
		}
	}
	if verifiedWAFAssets(v.Assets) || !req.Recovery {
		d.NextCheck.Confirm = "Send independent benign, protection and sibling traffic with X-Jul-WAF-Observation: 1; verify the origin and supply three fresh response references."
	}
	if s.deps.WAFVerification == nil {
		v.Benign, v.Protection, v.Sibling = "unavailable", "unavailable", "unavailable"
		return d
	}
	read := func(id, routeID string, expect int, interruption, sibling bool, controlBinding, ruleBinding string) string {
		if id == "" {
			return "missing"
		}
		if ctx.Err() != nil || !authorized() {
			return "unavailable"
		}
		d.Provenance.EvidenceReads++
		d.Provenance.RecordsRead += waf.MaxVerificationExchanges
		d.Provenance.BytesRead += wafVerificationExchangeReadBytes
		ev, state := s.deps.WAFVerification(id, now)
		if state != "observed" {
			return state
		}
		route := affected
		if sibling {
			route = siblingScope
			if route.policy == nil && route.unprotected &&
				installed.RouteProtection["id:"+routeID] == waf.VerificationUnprotected {
				route.policy = &WAFPolicySummary{Mode: waf.VerificationUnprotected}
			}
		}
		var origin wafVerificationOriginBinding
		if !interruption {
			origin = wafVerificationOriginForLocation(live.EffectiveConfig, route.location, versions)
		}
		result := checkWAFVerificationExchange(ev, id, routeID, route.scope, route.listen, route.policy, live, now, expect, interruption, origin, controlBinding)
		if result == "confirmed" && ruleBinding != "" && ev.RuleBinding != ruleBinding {
			return "incident_rule_mismatch_or_unavailable"
		}
		return result
	}
	expected := req.ExpectedBenignStatus
	benignControl := review.BenignControl
	recoveredRule := ""
	if req.Recovery {
		expected = before.Status
		recoveredRule = before.RuleBinding
		if review.RestoredBenignControl != "" {
			benignControl = review.RestoredBenignControl
		}
	}
	v.Benign = read(req.BenignObservation, before.RouteID, expected, req.Recovery, false, benignControl, recoveredRule)
	v.Protection = read(req.ProtectionObservation, before.RouteID, 0, true, false, review.ProtectionControl, "")
	if req.SiblingRouteID == "" || req.SiblingRouteID == before.RouteID {
		v.Sibling = "distinct_route_required"
	} else {
		v.Sibling = read(req.SiblingObservation, req.SiblingRouteID, req.ExpectedSiblingStatus, false, true, "", "")
	}
	if s.currentAuthority() != authority {
		d.WAFVerification = nil
		d.Code, d.Summary, d.Freshness.State = adminapi.DiagnosisStaleGeneration, "Configuration authority changed during the read.", "stale"
		return d
	}
	if v.Benign == "confirmed" && v.Protection == "confirmed" && v.Sibling == "confirmed" &&
		(!req.Recovery || verifiedWAFAssets(v.Assets)) {
		v.State, d.Code, d.Conclusion, d.Freshness.State = "live_verified", "waf.live_verified", adminapi.ConclusionObserved, "current"
		d.Summary = "The reviewed policy is serving. Fresh observations confirm that benign and sibling traffic received upstream responses and the protection control stopped before dispatch."
		if req.Recovery {
			v.State, d.Code = "recovery_verified", "waf.recovery_verified"
			d.Summary = "The previously installed candidate matched the review. The original configuration, policy, deployment assets and independently sent reviewed controls now match the recovery conditions."
		}
		d.NextCheck.Confirm = "Keep origin-side evidence with the review. Recheck after a serving publication, asset change or observation expiry."
	}
	return d
}

func wafPreviousVerificationPolicy(previous server.ServingPublication, review adminapi.WAFVerificationReview) string {
	if previous.WAF == nil || previous.WAF.Generation != previous.Generation {
		return "unavailable"
	}
	before := review.Context.Before
	route, installed := previous.WAF.Routes[before.RouteID]
	wantScope := "override"
	if review.Context.Scope == "global" {
		wantScope = "global"
	}
	if !installed || route.Listen != before.Listen || route.Scope != wantScope || route.Binding == "" || route.Binding != before.RouteBinding {
		return "scope_changed"
	}
	policy := route.Policy
	switch {
	case policy.Mode != "block" || policy.Policy != review.CandidatePolicy || policy.External != review.CandidateExternal:
		return "identity_changed"
	case policy.AssetSet == "" || review.CandidateAssetSet == "":
		return "asset_provenance_unavailable"
	case policy.AssetSet != review.CandidateAssetSet || policy.AssetState != review.CandidateAssetState:
		return "asset_scope_changed"
	default:
		return "matched"
	}
}

func (s *Server) wafVerificationPublication(ctx context.Context, r *http.Request, live server.LiveSnapshot, d *adminapi.Diagnosis,
	req adminapi.WAFVerificationRequest, authority ConfigAuthorityStatus, want string,
) string {
	before := req.Review.Context.Before
	if authority.IsFileOwned() {
		if req.ApplyID != "" || req.PromotionApplyID != "" {
			return "authority_mismatch"
		}
		if req.Activation == 0 {
			return "activation_required"
		}
		prevActivation, prevVersion := before.Activation, req.Review.Context.Target.ServingVersion
		if req.Recovery {
			prevActivation, prevVersion = before.Activation+1, req.Review.CandidateVersion
		}
		if req.Activation != live.ActivationID || live.ActivationID != prevActivation+1 ||
			live.PreviousPublication.ActivationID != prevActivation || live.PreviousPublication.EffectiveVersion != prevVersion {
			return "stale_activation"
		}
		if d.Target.ServingVersion != want {
			return "identity_changed"
		}
		return "confirmed"
	}
	if req.Activation != 0 {
		return "authority_mismatch"
	}
	receipt := func(id string) *adminapi.DiagnosisReload {
		if id == "" || ctx.Err() != nil {
			return nil
		}
		result, _, err := s.diagnoseReloadRead(ctx, r, adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionReload, ApplyID: id},
			adminapi.DiagnoseRequest{Target: &d.Target}, &atomic.Int32{})
		d.Provenance.EvidenceReads += result.Provenance.EvidenceReads
		d.Provenance.RecordsRead += result.Provenance.RecordsRead
		d.Provenance.BytesRead += result.Provenance.BytesRead
		if err != nil {
			return nil
		}
		return result.Reload
	}
	current := receipt(req.ApplyID)
	if current == nil || !current.ReceiptAvailable {
		return "receipt_unavailable"
	}
	if !current.Terminal {
		return "receipt_pending"
	}
	if current.TimedOut || !current.Published || current.Outcome != adminapi.ReloadOutcome(server.ReloadAppliedLive) {
		return "not_published"
	}
	if current.ServingRelation != "current" || current.PublicationActivation != live.ActivationID ||
		current.PublicationActivation <= before.Activation || current.ServingVersion != want {
		return "stale_receipt"
	}
	if req.Recovery {
		prior := receipt(req.PromotionApplyID)
		if current.Operation != string(ApplyOperationRollback) {
			return "rollback_required"
		}
		if !wafPromotionReceipt(prior) || prior.PublicationActivation != before.Activation+1 ||
			prior.PublicationActivation != live.PreviousPublication.ActivationID || prior.ServingVersion != req.Review.CandidateVersion {
			return "promotion_receipt_unavailable_or_stale"
		}
	} else if !wafPromotionReceipt(current) {
		return "promotion_receipt_required"
	} else if live.PreviousPublication.ActivationID != before.Activation ||
		live.PreviousPublication.EffectiveVersion != req.Review.Context.Target.ServingVersion {
		return "reviewed_baseline_superseded"
	}
	return "confirmed"
}

func wafPromotionReceipt(r *adminapi.DiagnosisReload) bool {
	if r == nil || !r.ReceiptAvailable || !r.Terminal || r.TimedOut || !r.Published ||
		r.Outcome != adminapi.ReloadOutcome(server.ReloadAppliedLive) {
		return false
	}
	switch ApplyOperation(r.Operation) {
	case ApplyOperationConfigApply, ApplyOperationPatchApply, ApplyOperationLegacyRaw, ApplyOperationSettings, ApplyOperationAdoptExternal:
		return true
	}
	return false
}

func (s *Server) wafVerificationAssets(req adminapi.WAFVerificationRequest, live server.LiveSnapshot, now time.Time) string {
	before := req.Review.Context.Before
	if before != nil && before.AssetState == "none" && before.AssetSet != "" {
		return "no_external_assets"
	}
	proof := req.Assets
	if proof == nil {
		return "missing"
	}
	if proof.ReviewBinding != req.Review.Binding || !proof.Valid(s.deps.EffectiveVersions) {
		return "invalid_proof"
	}
	start, startErr := time.Parse(time.RFC3339Nano, proof.StartedAt)
	end, endErr := time.Parse(time.RFC3339Nano, proof.CheckedAt)
	if startErr != nil || endErr != nil || live.PublishedAt.IsZero() || !start.After(live.PublishedAt) ||
		end.Before(start) || end.After(now) || now.Sub(start) > adminapi.WAFAssetProofTTL {
		return "stale_proof"
	}
	if proof.State == "verified" && (before == nil || before.AssetState != "present" ||
		proof.AssetState != before.AssetState || proof.AssetSet == "" || proof.AssetSet != before.AssetSet) {
		return "deployment_asset_set_unverified"
	}
	return proof.State
}

func verifiedWAFAssets(state string) bool {
	return state == "verified" || state == "no_external_assets"
}

type wafVerificationRouteScope struct {
	scope, listen string
	server        *config.ServerConfig
	location      *config.LocationConfig
	policy        *WAFPolicySummary
	unprotected   bool
}

func (r wafVerificationRouteScope) binding(versions *versionid.Context) string {
	if r.location == nil {
		return ""
	}
	return waf.VerificationRouteBinding(versions, *r.server, *r.location)
}

func wafVerificationScope(cfg *config.Config, installed *WAFEffectivePolicy, routeID string) wafVerificationRouteScope {
	position, ok := installed.routeIDs[routeID]
	if !ok || cfg == nil || position[0] < 0 || position[0] >= len(cfg.Servers) {
		return wafVerificationRouteScope{}
	}
	srv := &cfg.Servers[position[0]]
	if position[1] < 0 || position[1] >= len(srv.Locations) {
		return wafVerificationRouteScope{}
	}
	loc := &srv.Locations[position[1]]
	if loc.Withdrawn || loc.RouteID == nil || *loc.RouteID != routeID {
		return wafVerificationRouteScope{}
	}
	out := wafVerificationRouteScope{scope: "global", listen: srv.Listen, server: srv, location: loc}
	if loc.WAF == nil {
		out.policy, out.unprotected = installed.Global, !cfg.WAF.Enabled
	} else {
		out.scope, out.unprotected = "override", !loc.WAF.Enabled
		if ov := installed.overrideIDs[routeID]; ov != nil && ov.Listen == srv.Listen && ov.Enabled {
			out.policy = ov.Policy
		}
	}
	return out
}

func checkWAFVerificationExchange(ev waf.VerificationExchange, id, route, scope, listen string, policy *WAFPolicySummary,
	live server.LiveSnapshot, now time.Time, expected int, interruption bool, origin wafVerificationOriginBinding, controlBinding string,
) string {
	enforcement := "enforced"
	if policy != nil && policy.Mode == waf.VerificationUnprotected && !interruption && controlBinding == "" {
		enforcement = waf.VerificationUnprotected
	}
	switch {
	case ev.ID != id || ev.Incomplete || ev.PartialOrHijacked || ev.Time.IsZero() || ev.Time.After(now):
		return "incomplete"
	case now.Sub(ev.Time) > waf.VerificationExchangeTTL:
		return "expired"
	case ev.Generation != live.Generation || ev.Time.Before(live.PublishedAt):
		return "stale_activation"
	case ev.RouteID != route || ev.Scope != scope || ev.Listen != listen || policy == nil:
		return "scope_mismatch"
	case ev.Mode != policy.Mode || ev.PolicyDigest != policy.PolicyDigest || ev.ExternalDigest != policy.ExternalDigest:
		return "policy_mismatch"
	case ev.Decision != "" && ev.Decision != "policy_interruption":
		return ev.Decision
	case ev.Enforcement != enforcement:
		return "inspection_not_enforced"
	}
	if interruption {
		if ev.Outcome != waf.OutcomeInterruptedRequest || ev.Decision != "policy_interruption" || ev.Mode != "block" || ev.EnteredHandler || ev.UpstreamResponse ||
			ev.Status < 400 || expected != 0 && ev.Status != expected {
			return "expected_waf_interruption_missing"
		}
	} else {
		if expected == 0 {
			return "expected_status_required"
		}
		if !ev.EnteredHandler || !ev.UpstreamResponse {
			return "upstream_response_missing"
		}
		if origin.direct == "" && origin.pool == "" {
			return "origin_not_pinned"
		}
		if origin.direct != "" && origin.direct != ev.ResponderBinding ||
			origin.pool != "" && (origin.pool != ev.PoolBinding || !slices.Contains(origin.members, ev.ResponderBinding)) {
			return "wrong_origin"
		}
		if (ev.Outcome != waf.OutcomeClean && ev.Outcome != waf.OutcomeMatchedObserved) ||
			ev.Status != expected || ev.OriginStatus != expected {
			return "unexpected_outcome"
		}
	}
	if controlBinding != "" {
		if ev.ControlBinding == "" {
			return "control_binding_unavailable"
		}
		if ev.ControlBinding != controlBinding {
			return "reviewed_control_mismatch"
		}
	}
	return "confirmed"
}

type wafVerificationOriginBinding struct {
	direct, pool string
	members      []string
}

const maxWAFVerificationPoolMembers = 64

// A named static pool is the logical origin. Require its native identity and
// the concrete responding member, not merely that some request got a response.
func wafVerificationOriginForLocation(cfg *config.Config, loc *config.LocationConfig, versions *versionid.Context) wafVerificationOriginBinding {
	if loc == nil || versions == nil {
		return wafVerificationOriginBinding{}
	}
	action, err := router.ActionOf(*loc)
	if err != nil || action != router.ActionProxy || loc.GRPC || loc.Withdrawn {
		return wafVerificationOriginBinding{}
	}
	target, err := url.Parse(loc.ProxyPass)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" {
		return wafVerificationOriginBinding{}
	}
	for _, pool := range cfg.Upstreams {
		if pool.Name == target.Host {
			if len(pool.Servers) == 0 || len(pool.Servers) > maxWAFVerificationPoolMembers ||
				pool.Discovery != nil && pool.Discovery.Type != "" && pool.Discovery.Type != "static" {
				return wafVerificationOriginBinding{}
			}
			binding := wafVerificationOriginBinding{pool: waf.VerificationPoolBinding(versions, pool.Name, target.Scheme)}
			for _, member := range pool.Servers {
				binding.members = append(binding.members, versions.Digest(waf.VerificationOriginDomain, []byte(upstream.ServerLabel(member.Address, target.Scheme))))
			}
			return binding
		}
	}
	return wafVerificationOriginBinding{direct: versions.Digest(waf.VerificationOriginDomain, []byte(upstream.ServerLabel(target.Host, target.Scheme)))}
}
