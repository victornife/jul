// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package adminapi

const (
	DiagnosisQuestionDiscovery         = "discovery"
	DiagnosisDiscoveryStatic           = "discovery.static"
	DiagnosisDiscoveryPending          = "discovery.pending"
	DiagnosisDiscoveryAccepted         = "discovery.accepted"
	DiagnosisDiscoveryAcceptedEmpty    = "discovery.accepted_empty"
	DiagnosisDiscoveryRecovered        = "discovery.recovered"
	DiagnosisDiscoveryFailed           = "discovery.refresh_failed"
	DiagnosisDiscoveryEmpty            = "discovery.refresh_empty"
	DiagnosisDiscoveryDenied           = "discovery.egress_denied"
	DiagnosisDiscoveryPermissionDenied = "discovery.permission_denied"
)

type DiagnosisDiscovery struct {
	Source           string                     `json:"source"`
	Provider         string                     `json:"provider,omitempty"`
	Worker           uint64                     `json:"worker,omitempty"`
	EgressGeneration uint64                     `json:"egress_generation,omitempty"`
	ActivationID     uint64                     `json:"activation_id"`
	SampledAt        string                     `json:"sampled_at"`
	ConsulCompiled   bool                       `json:"consul_compiled"`
	KubeCompiled     bool                       `json:"kubernetes_compiled"`
	Refreshing       bool                       `json:"refreshing"`
	LatestOutcome    string                     `json:"latest_outcome,omitempty"`
	LatestFinishedAt string                     `json:"latest_finished_at,omitempty"`
	AcceptedAt       string                     `json:"accepted_at,omitempty"`
	AcceptedAgeMS    *int64                     `json:"accepted_age_ms,omitempty"`
	AcceptedChanged  *bool                      `json:"accepted_membership_changed,omitempty"`
	RecoveredAt      string                     `json:"recovered_at,omitempty"`
	Membership       *DiagnosisDiscoveryMembers `json:"membership,omitempty"`
	Fallback         *UpstreamFallback          `json:"fallback,omitempty"`
}

type DiagnosisDiscoveryMembers struct {
	Source           string                     `json:"source"`
	Retained         bool                       `json:"retained"`
	EmptyInstalledAt string                     `json:"empty_installed_at,omitempty"`
	Total            int                        `json:"total"`
	Truncated        bool                       `json:"truncated"`
	Eligible         *int                       `json:"eligible,omitempty"`
	OrdinaryEligible *int                       `json:"ordinary_eligible,omitempty"`
	ProbeEligible    *int                       `json:"probe_eligible,omitempty"`
	Sampled          []DiagnosisDiscoveryMember `json:"samples"`
}

type DiagnosisDiscoveryMember struct {
	Active     string `json:"active"`
	Circuit    string `json:"circuit"`
	AtCapacity bool   `json:"at_capacity"`
	Eligible   bool   `json:"eligible"`
}
