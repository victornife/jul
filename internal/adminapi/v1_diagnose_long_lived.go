// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package adminapi

// DiagnosisLongLived separates installed scope, retained population evidence and
// an optional exact native gRPC call. L4 has no exact-reference interface.
type DiagnosisLongLived struct {
	Owner             string                      `json:"owner"`
	State             string                      `json:"state"`
	Activation        uint64                      `json:"activation,omitempty"`
	WindowSeconds     int                         `json:"window_seconds"`
	ActiveCapacity    int                         `json:"active_capacity"`
	RecentCapacity    int                         `json:"recent_capacity"`
	ActiveOmitted     int                         `json:"active_omitted"`
	RecentRingWrapped bool                        `json:"recent_ring_wrapped"`
	ScopeLimitReached bool                        `json:"scope_limit_reached"`
	Installed         []DiagnosisStreamScope      `json:"installed"`
	Population        []DiagnosisStreamPopulation `json:"population"`
	Exact             *DiagnosisStreamRecord      `json:"exact,omitempty"`
}

type DiagnosisStreamScope struct {
	Transport  string                    `json:"transport"`
	Listen     string                    `json:"listen"`
	RouteID    string                    `json:"route_id,omitempty"`
	Pool       string                    `json:"pool,omitempty"`
	PoolScheme string                    `json:"pool_scheme,omitempty"`
	Match      string                    `json:"match,omitempty"`
	Withdrawn  bool                      `json:"withdrawn,omitempty"`
	Occupancy  *DiagnosisStreamOccupancy `json:"occupancy,omitempty"`
	PoolState  *DiagnosisStreamPoolState `json:"pool_state,omitempty"`
}

type DiagnosisStreamOccupancy struct {
	Active  int `json:"active"`
	Pending int `json:"pending"`
	Cap     int `json:"cap,omitempty"`
}

type DiagnosisStreamPoolState struct {
	Members int   `json:"members"`
	Active  int64 `json:"active"`
	Pending int64 `json:"pending"`
	Cap     int64 `json:"cap,omitempty"`
}

// A population row counts retained units, not all traffic. Progress counts
// wire messages for gRPC, relayed bytes for TCP and datagrams for UDP.
type DiagnosisStreamPopulation struct {
	Scope              DiagnosisStreamScope `json:"scope"`
	Transport          string               `json:"transport"`
	Activation         uint64               `json:"activation,omitempty"`
	Generation         uint64               `json:"generation,omitempty"`
	Freshness          string               `json:"freshness"`
	Phase              string               `json:"phase"`
	Stage              string               `json:"stage"`
	Outcome            string               `json:"outcome,omitempty"`
	Reason             string               `json:"reason,omitempty"`
	Selection          string               `json:"selection,omitempty"`
	Status             string               `json:"grpc_status,omitempty"`
	Dispatched         bool                 `json:"dispatched"`
	Count              int                  `json:"count"`
	Up                 uint64               `json:"up"`
	Down               uint64               `json:"down"`
	Reused             uint64               `json:"reused"`
	DialAttempts       uint64               `json:"dial_attempts,omitempty"`
	DialFailures       uint64               `json:"dial_failures,omitempty"`
	LastDialFailure    string               `json:"last_dial_failure,omitempty"`
	DecisionProvenance string               `json:"decision_provenance,omitempty"`
}

type DiagnosisStreamRecord struct {
	DiagnosisStreamPopulation
	Reference         string `json:"reference"`
	Backend           string `json:"backend,omitempty"`
	StartedAt         string `json:"started_at"`
	EndedAt           string `json:"ended_at,omitempty"`
	InputEOF          bool   `json:"input_eof"`
	UpstreamHeaders   bool   `json:"upstream_headers"`
	TimeoutAdvertised bool   `json:"timeout_advertised"`
}
