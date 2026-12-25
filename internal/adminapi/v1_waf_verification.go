// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package adminapi

import (
	"crypto/subtle"
	"encoding/json"
	"time"

	"jul/internal/versionid"
)

const (
	WAFReviewDomain     = "waf-verification-review-v1"
	WAFAssetProofDomain = "waf-verification-asset-proof-v1"
	WAFReviewLifetime   = 24 * time.Hour
	WAFAssetProofTTL    = 2 * time.Minute
)

type WAFVerificationBefore struct {
	Activation     uint64 `json:"activation"`
	Authority      string `json:"authority"`
	RouteID        string `json:"route_id"`
	Listen         string `json:"listen"`
	RouteBinding   string `json:"route_binding"`
	RuleBinding    string `json:"rule_binding"`
	RawVersion     string `json:"raw_version"`
	ExternalDigest string `json:"external_digest"`
	AssetState     string `json:"asset_state"`
	AssetSet       string `json:"asset_set"`
	Outcome        string `json:"outcome"`
	Status         int    `json:"status"`
}

// WAFVerificationReview is a bounded, node-keyed attestation from the
// existing local evaluator. It is not a proposal or permission to publish.
type WAFVerificationReview struct {
	Context               WAFEvaluationContext `json:"context"`
	CandidateVersion      string               `json:"candidate_version"`
	CandidateRaw          string               `json:"candidate_raw_version"`
	CandidatePolicy       string               `json:"candidate_policy"`
	CandidateExternal     string               `json:"candidate_external"`
	CandidateAssetState   string               `json:"candidate_asset_state"`
	CandidateAssetSet     string               `json:"candidate_asset_set"`
	BenignControl         string               `json:"benign_control"`
	RestoredBenignControl string               `json:"restored_benign_control,omitempty"`
	ProtectionControl     string               `json:"protection_control"`
	Evaluation            string               `json:"evaluation"`
	EvaluatedAt           string               `json:"evaluated_at"`
	ExpiresAt             string               `json:"expires_at"`
	Binding               string               `json:"binding"`
}

func (r WAFVerificationReview) Sign(v *versionid.Context) string {
	r.Binding = ""
	raw, _ := json.Marshal(r)
	return v.Digest(WAFReviewDomain, raw)
}

func (r WAFVerificationReview) Valid(v *versionid.Context) bool {
	return subtle.ConstantTimeCompare([]byte(r.Sign(v)), []byte(r.Binding)) == 1
}

type WAFAssetProof struct {
	ReviewBinding string `json:"review_binding"`
	StartedAt     string `json:"started_at"`
	CheckedAt     string `json:"checked_at"`
	State         string `json:"state"`
	AssetState    string `json:"asset_state"`
	AssetSet      string `json:"asset_set"`
	Binding       string `json:"binding"`
}

func (p WAFAssetProof) Sign(v *versionid.Context) string {
	p.Binding = ""
	raw, _ := json.Marshal(p)
	return v.Digest(WAFAssetProofDomain, raw)
}

func (p WAFAssetProof) Valid(v *versionid.Context) bool {
	return subtle.ConstantTimeCompare([]byte(p.Sign(v)), []byte(p.Binding)) == 1
}

type WAFVerificationRequest struct {
	Review                *WAFVerificationReview `json:"review,omitempty"`
	Recovery              bool                   `json:"recovery,omitempty"`
	ApplyID               string                 `json:"apply_id,omitempty"`
	PromotionApplyID      string                 `json:"promotion_apply_id,omitempty"`
	Activation            uint64                 `json:"activation,omitempty"`
	BenignObservation     string                 `json:"benign_observation,omitempty"`
	ProtectionObservation string                 `json:"protection_observation,omitempty"`
	SiblingObservation    string                 `json:"sibling_observation,omitempty"`
	SiblingRouteID        string                 `json:"sibling_route_id,omitempty"`
	ExpectedBenignStatus  int                    `json:"expected_benign_status,omitempty"`
	ExpectedSiblingStatus int                    `json:"expected_sibling_status,omitempty"`
	Assets                *WAFAssetProof         `json:"assets,omitempty"`
}

type DiagnosisWAFVerification struct {
	State       string `json:"state"`
	Authority   string `json:"authority,omitempty"`
	Activation  uint64 `json:"activation,omitempty"`
	Evaluation  string `json:"evaluation"`
	Publication string `json:"publication"`
	Policy      string `json:"installed_policy"`
	PriorPolicy string `json:"previous_policy,omitempty"`
	Assets      string `json:"assets"`
	Benign      string `json:"benign_exchange"`
	Protection  string `json:"protection_control"`
	Sibling     string `json:"sibling_control"`
	Capacity    int    `json:"observation_capacity,omitempty"`
	TTLSeconds  int    `json:"observation_ttl_seconds,omitempty"`
}
