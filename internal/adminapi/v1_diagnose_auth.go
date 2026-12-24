// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package adminapi

// DiagnosisAuth is a window of route-local auth decisions, not a correlation
// with one request or an account of the route's final HTTP responses.
type DiagnosisAuth struct {
	Owner            string               `json:"owner"`
	State            string               `json:"state"`
	ActivationID     uint64               `json:"activation_id"`
	Listener         string               `json:"listener,omitempty"`
	EgressPolicy     string               `json:"egress_policy,omitempty"`
	EgressGeneration uint64               `json:"egress_generation,omitempty"`
	WindowStart      string               `json:"window_start"`
	WindowEnd        string               `json:"window_end"`
	RetentionSeconds int                  `json:"retention_seconds"`
	Checks           []DiagnosisAuthCheck `json:"checks"`
}

type DiagnosisAuthCheck struct {
	Stage    string                 `json:"stage"`
	State    string                 `json:"state"`
	Outcomes []DiagnosisAuthOutcome `json:"outcomes"`
}

type DiagnosisAuthOutcome struct {
	Reason string `json:"reason"`
	Count  uint64 `json:"count"`
}
