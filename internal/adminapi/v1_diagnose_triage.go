// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package adminapi

// DiagnosisTriage separates a sampled population from a current pool gauge.
type DiagnosisTriage struct {
	Scope        DiagnosisTriageScope   `json:"scope"`
	Fallback     string                 `json:"fallback,omitempty"`
	State        string                 `json:"state"`
	Owner        string                 `json:"owner"`
	Population   string                 `json:"population"`
	ActivationID uint64                 `json:"activation_id"`
	Window       *DiagnosisTriageWindow `json:"window,omitempty"`
	Pool         *DiagnosisTriagePool   `json:"pool,omitempty"`
}

type DiagnosisTriageScope struct {
	Kind     string `json:"kind"`
	Name     string `json:"name,omitempty"`
	Scheme   string `json:"scheme,omitempty"`
	Listener string `json:"listener,omitempty"`
}

type DiagnosisTriageWindow struct {
	Start        string                `json:"start"`
	End          string                `json:"end"`
	Impact       DiagnosisTriageImpact `json:"impact"`
	Ranked       []DiagnosisTriageRank `json:"ranked,omitempty"`
	Buckets      []DiagnosisTriageRank `json:"buckets,omitempty"`
	RankingState string                `json:"ranking_state,omitempty"`
}

type DiagnosisTriageRank struct {
	Scope  DiagnosisTriageScope  `json:"scope"`
	Impact DiagnosisTriageImpact `json:"impact"`
}

type DiagnosisTriageImpact struct {
	Requests              uint64                   `json:"requests"`
	HTTP5xx               uint64                   `json:"http_5xx"`
	Affected              uint64                   `json:"affected"`
	Failures              []DiagnosisTriageFailure `json:"failures"`
	LastClassifiedFailure string                   `json:"last_classified_failure,omitempty"`
	LastFailureAt         string                   `json:"last_failure_at,omitempty"`
}

type DiagnosisTriageFailure struct {
	Class    string `json:"class"`
	Requests uint64 `json:"requests"`
}

type DiagnosisTriagePool struct {
	Name       string `json:"name"`
	Scheme     string `json:"scheme"`
	Owner      string `json:"owner"`
	State      string `json:"state"`
	CapturedAt string `json:"captured_at"`
	Members    int    `json:"members"`
	Eligible   *int   `json:"eligible,omitempty"`
	Active     int64  `json:"active"`
	MaxActive  int64  `json:"max_active"`
	Pending    int64  `json:"pending"`
	MaxPending int64  `json:"max_pending"`
}
