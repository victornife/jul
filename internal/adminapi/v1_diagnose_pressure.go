// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package adminapi

const (
	DiagnosisQuestionPressure  = "pressure"
	DiagnosisQuestionAdmission = "admission"
	DiagnosisPressureSampled   = "pressure.sampled"
	DiagnosisAdmissionQueued   = "admission.queue_observed"
	DiagnosisAdmissionQuiet    = "admission.quiet"
	DiagnosisAdmissionUncapped = "admission.cap_disabled"
)

type DiagnosisPressure struct {
	Process    *DiagnosisProcessCapacity    `json:"process,omitempty"`
	Inspection *DiagnosisInspectionPressure `json:"inspection,omitempty"`
}

type DiagnosisProcessCapacity struct {
	Source                string  `json:"source"`
	SampledAt             string  `json:"sampled_at"`
	RSSBytes              *uint64 `json:"rss_bytes,omitempty"`
	DescriptorKind        string  `json:"descriptor_kind"`
	OpenDescriptors       *uint64 `json:"open_descriptors,omitempty"`
	DescriptorLimit       *uint64 `json:"descriptor_limit,omitempty"`
	DescriptorHeadroom    *uint64 `json:"descriptor_headroom,omitempty"`
	DescriptorState       string  `json:"descriptor_state"`
	DescriptorLimitSource string  `json:"descriptor_limit_source"`
}

type DiagnosisInspectionPressure struct {
	Source            string                        `json:"source"`
	SampledAt         string                        `json:"sampled_at"`
	LimitsVersion     uint64                        `json:"limits_version"`
	Mode              string                        `json:"mode"`
	MaxBytes          uint64                        `json:"max_accounted_bytes"`
	UsedBytes         uint64                        `json:"used_accounted_bytes"`
	MaxEvaluations    int                           `json:"max_evaluations"`
	ActiveEvaluations uint64                        `json:"active_evaluations"`
	QueuedEvaluations uint64                        `json:"queued_evaluations"`
	Decisions         []DiagnosisInspectionDecision `json:"decisions_since_boot"`
}

type DiagnosisInspectionDecision struct {
	Reason      string `json:"reason"`
	Refused     uint64 `json:"refused"`
	WouldRefuse uint64 `json:"would_refuse"`
}

type DiagnosisAdmission struct {
	ActivationID uint64                   `json:"activation_id"`
	Transports   []DiagnosisTransportGate `json:"transports"`
}

type DiagnosisTransportGate struct {
	Transport string                    `json:"transport"`
	Source    string                    `json:"source"`
	State     string                    `json:"state"`
	Queue     *DiagnosisConnectionQueue `json:"queue,omitempty"`
}

type DiagnosisConnectionQueue struct {
	WindowStart string `json:"window_start"`
	SampledAt   string `json:"sampled_at"`
	Limit       int    `json:"limit"`
	Active      int    `json:"active"`
	Waiting     int    `json:"waiting"`
	Queued      uint64 `json:"queued"`
}
