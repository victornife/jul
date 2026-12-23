// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package adminapi

// DiagnosisChangeReferences names native artifacts; none is evidence merely
// because it was supplied by the operator.
type DiagnosisChangeReferences struct {
	RecoveryApplyID       string `json:"recovery_apply_id,omitempty"`
	RestoredSourceVersion string `json:"restored_source_version,omitempty"`
	PriorActivation       uint64 `json:"prior_activation,omitempty"`
	RestoredActivation    uint64 `json:"restored_activation,omitempty"`
	ControlRouteID        string `json:"control_route_id,omitempty"`
	RouteRequestID        string `json:"route_request_id,omitempty"`
	PriorRequestID        string `json:"prior_request_id,omitempty"`
	ControlRequestID      string `json:"control_request_id,omitempty"`
}

// DiagnosisChange keeps publication, persisted source and sampled behavior
// separate. A healthy sample does not prove why the prior behavior changed.
type DiagnosisChange struct {
	State        string                `json:"state"`
	Authority    string                `json:"config_authority"`
	ActivationID uint64                `json:"activation_id"`
	Original     *DiagnosisReload      `json:"original,omitempty"`
	Recovery     *DiagnosisReload      `json:"recovery,omitempty"`
	Disk         *DiagnosisDisk        `json:"disk,omitempty"`
	History      *DiagnosisHistory     `json:"history,omitempty"`
	Route        *DiagnosisTriage      `json:"route,omitempty"`
	Control      *DiagnosisTriage      `json:"control,omitempty"`
	RouteCheck   *DiagnosisChangeCheck `json:"route_check,omitempty"`
	PriorCheck   *DiagnosisChangeCheck `json:"prior_check,omitempty"`
	ControlCheck *DiagnosisChangeCheck `json:"control_check,omitempty"`
}

type DiagnosisChangeCheck struct {
	Time           string `json:"time"`
	RouteID        string `json:"route_id"`
	RequestID      string `json:"request_id"`
	Status         int    `json:"status"`
	Generation     uint64 `json:"generation"`
	CompletedAt    string `json:"completed_at"`
	ResponseSource string `json:"response_source,omitempty"`
}

type DiagnosisHistory struct {
	SnapshotID string `json:"snapshot_id"`
	ApplyID    string `json:"apply_id"`
}
