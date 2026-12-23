// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package adminapi

const (
	SelectiveProposalSchema   = "jul.selective-proposal.v1"
	NativeSharingIntentSchema = "jul.native-sharing-review-intent.v1"
	ProposalNativeReview      = "native_review"
	ProposalRouteTarget       = "route_target"
	ProposalHealthPath        = "http_health_path"
	ProposalRouteRate         = "route_rate_limit"
	ProposalBackendTLSName    = "backend_tls_server_name"
	ProposalGRPCUnaryMapping  = "grpc_unary_mapping"
	ProposalPluginRevision    = "plugin_revision"
)

// SelectiveProposal is a closed recipe invocation; it cannot carry patch operations.
type SelectiveProposal struct {
	Recipe   string         `json:"recipe"`
	Intent   ProposalIntent `json:"intent"`
	ReviewID string         `json:"review_id,omitempty"`
}

type ProposalIntent struct {
	// OwnerReference identifies an operator-confirmed owner or an approval
	// record. Jul carries the reference, not an attestation that it is genuine.
	OwnerReference string               `json:"owner_reference"`
	Pool           string               `json:"pool,omitempty"`
	Member         string               `json:"member,omitempty"`
	ReadinessPath  string               `json:"readiness_path,omitempty"`
	ServerName     string               `json:"server_name,omitempty"`
	RPC            string               `json:"rpc,omitempty"`
	Rate           int                  `json:"rate,omitempty"`
	PluginRevision PluginRevisionIntent `json:"plugin_revision,omitzero"`
}

type PluginRevisionIntent struct {
	HistoryID string `json:"history_id"`
	Filename  string `json:"filename"`
	Digest    string `json:"digest"`
}

type ProposalEdit struct {
	Resource string `json:"resource"`
	Field    string `json:"field"`
	Before   string `json:"before"`
	After    string `json:"after"`
}

type ProposalRouteConsumer struct {
	RouteID     string   `json:"route_id,omitempty"`
	Listen      string   `json:"listen"`
	ServerNames []string `json:"server_names"`
	Match       string   `json:"match"`
	Path        string   `json:"path"`
}

type SelectiveProposalReview struct {
	Recipe            string                  `json:"recipe"`
	Intent            ProposalIntent          `json:"intent"`
	ReviewID          string                  `json:"review_id"`
	Edit              ProposalEdit            `json:"edit"`
	Evidence          []DiagnosisEvidence     `json:"evidence"`
	EvidenceExpiresAt string                  `json:"evidence_expires_at"`
	Verification      string                  `json:"verification"`
	Recovery          string                  `json:"recovery"`
	RouteConsumers    []ProposalRouteConsumer `json:"route_consumers,omitempty"`
}

// NativeSharingIntent deliberately has neither an op nor an ops field. It
// carries no candidate bytes and grants no apply or retirement override.
type NativeSharingIntent struct {
	Schema          string            `json:"schema"`
	RouteID         string            `json:"route_id"`
	Pool            string            `json:"pool"`
	BaseVersion     string            `json:"base_version"`
	Authority       ProposalAuthority `json:"authority"`
	Target          DiagnosisTarget   `json:"target"`
	EvidenceExpiry  string            `json:"evidence_expires_at"`
	ReviewID        string            `json:"review_id"`
	Warning         string            `json:"warning"`
	RetirementBound string            `json:"retirement_bound"`
}

type SelectivePatchOperation struct {
	Op             string                `json:"op"`
	Listen         string                `json:"listen,omitempty"`
	ServerNames    *[]string             `json:"server_names,omitempty"`
	MatchType      string                `json:"match_type,omitempty"`
	Path           string                `json:"path,omitempty"`
	Upstream       string                `json:"upstream,omitempty"`
	ServerName     string                `json:"server_name,omitempty"`
	HealthCheck    *ProposalHealthCheck  `json:"health_check,omitempty"`
	RateLimit      *ProposalRateLimit    `json:"rate_limit,omitempty"`
	UnaryMapping   *ProposalUnaryMapping `json:"unary_mapping,omitempty"`
	PluginRevision *PluginRevisionPatch  `json:"plugin_revision,omitempty"`
}

type PluginRevisionPatch struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type ProposalUnaryMapping struct {
	DescriptorSHA256 string `json:"descriptor_sha256"`
	Method           string `json:"method"`
	Path             string `json:"path"`
	FromRPC          string `json:"from_rpc"`
	ToRPC            string `json:"to_rpc"`
}

type ProposalHealthCheck struct {
	Enabled            bool   `json:"enabled"`
	Type               string `json:"type"`
	Path               string `json:"path"`
	Host               string `json:"host,omitempty"`
	Interval           string `json:"interval"`
	Timeout            string `json:"timeout"`
	HealthyThreshold   int    `json:"healthy_threshold"`
	UnhealthyThreshold int    `json:"unhealthy_threshold"`
	ExpectStatus       []int  `json:"expect_status,omitempty"`
}

type ProposalRateLimit struct {
	Enabled bool   `json:"enabled"`
	Rate    int    `json:"rate"`
	Burst   int    `json:"burst"`
	Key     string `json:"key"`
}
