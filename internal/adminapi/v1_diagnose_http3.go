// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package adminapi

const (
	DiagnosisQuestionHTTP3    = "http3"
	DiagnosisHTTP3Listeners   = "http3.listeners"
	DiagnosisHTTP3Unavailable = "http3.capability_unavailable"
	DiagnosisHTTP3Disabled    = "http3.disabled"
	DiagnosisHTTP3NotActive   = "http3.not_active"
	DiagnosisHTTP3BindFailed  = "http3.bind_failed"
	DiagnosisHTTP3Degraded    = "http3.degraded"
	DiagnosisHTTP3Queued      = "http3.admission_wait"
	DiagnosisHTTP3TLSRefused  = "http3.client_auth_refused"
	DiagnosisHTTP3Quiet       = "http3.quiet"
	DiagnosisHTTP3Observed    = "http3.local_serving_observed"
)

type DiagnosisHTTP3 struct {
	ActivationID  uint64                  `json:"activation_id"`
	Compiled      bool                    `json:"compiled"`
	Listeners     []string                `json:"listeners"`
	MoreListeners bool                    `json:"more_listeners,omitempty"`
	Listener      *DiagnosisHTTP3Listener `json:"listener,omitempty"`
}

type DiagnosisHTTP3Listener struct {
	Source             string                              `json:"source"`
	Listen             string                              `json:"listen"`
	TLS                bool                                `json:"tls"`
	Configured         bool                                `json:"configured"`
	QUICState          string                              `json:"quic_state"`
	AltSvc             string                              `json:"alt_svc"`
	Failure            string                              `json:"failure,omitempty"`
	FailedAt           string                              `json:"failed_at,omitempty"`
	WindowSeconds      int                                 `json:"window_seconds"`
	TCPObservation     string                              `json:"tcp_observation"`
	HTTP3Observation   string                              `json:"http3_observation"`
	CertificateVerdict string                              `json:"certificate_verdict,omitempty"`
	Observations       []DiagnosisHTTP3ProtocolObservation `json:"observations"`
}

type DiagnosisHTTP3ProtocolObservation struct {
	Protocol             string `json:"protocol"`
	ActivationID         uint64 `json:"activation_id"`
	ConnectionActivation uint64 `json:"connection_activation_id,omitempty"`
	State                string `json:"state"`
	Time                 string `json:"time"`
}
