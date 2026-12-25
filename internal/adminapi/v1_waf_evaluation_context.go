// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package adminapi

import "encoding/json"

const WAFEvaluationContextSchema = "jul.waf-evaluation-context.v1"
const WAFEvaluationBindingDomain = "waf-evaluation-context-v1"
const WAFBeforeBindingDomain = "waf-verification-before-v1"

type WAFEvaluationContextRequest struct {
	Target         DiagnosisTarget `json:"target"`
	EventID        string          `json:"event_id"`
	PolicyDigest   string          `json:"policy_digest"`
	OperatorBenign bool            `json:"operator_classified_benign"`
}

// WAFEvaluationContext contains neither a request replay nor a policy change.
type WAFEvaluationContext struct {
	Schema       string          `json:"schema"`
	Target       DiagnosisTarget `json:"target"`
	EventID      string          `json:"event_id"`
	PolicyDigest string          `json:"policy_digest"`
	Scope        string          `json:"scope"`
	ExpiresAt    string          `json:"expires_at"`
	Binding      string          `json:"binding"`
	// Before is present only for an exact policy interruption on a stable route.
	Before        *WAFVerificationBefore `json:"before,omitempty"`
	BeforeBinding string                 `json:"before_binding,omitempty"`
}

func (c WAFEvaluationContext) BindingBytes() ([]byte, error) {
	c.Binding = ""
	// Preserve the original v1 evaluation binding for older local evaluators.
	c.Before, c.BeforeBinding = nil, ""
	return json.Marshal(c)
}

func (c WAFEvaluationContext) BeforeBindingBytes() ([]byte, error) {
	c.BeforeBinding = ""
	return json.Marshal(c)
}
