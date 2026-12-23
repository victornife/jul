// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package adminclient

import (
	"context"
	"encoding/json"

	"jul/internal/adminapi"
)

// RouteCorrectionProposalResponse carries the server-owned native assessment
// without reinterpreting its nested patch diff in the transport package.
type RouteCorrectionProposalResponse struct {
	Schema       string                             `json:"schema"`
	Action       string                             `json:"action"`
	State        string                             `json:"state"`
	FindingCode  string                             `json:"finding_code"`
	RequestID    string                             `json:"request_id"`
	Target       adminapi.DiagnosisTarget           `json:"target"`
	Authority    adminapi.ProposalAuthority         `json:"authority"`
	BaseVersion  string                             `json:"base_version"`
	Operation    *adminapi.RouteCorrectionOperation `json:"operation,omitempty"`
	Assessment   json.RawMessage                    `json:"assessment"`
	Handoff      string                             `json:"handoff"`
	Selective    *adminapi.SelectiveProposalReview  `json:"selective,omitempty"`
	Patch        *adminapi.SelectivePatchOperation  `json:"patch_operation,omitempty"`
	NativeIntent *adminapi.NativeSharingIntent      `json:"native_intent,omitempty"`
}

// RouteCorrectionProposal delegates the S1 evidence and candidate semantics to
// the admin server. It never writes, applies, stages, or reloads configuration.
func (c *Client) RouteCorrectionProposal(
	ctx context.Context,
	req adminapi.RouteCorrectionProposalRequest,
) (RouteCorrectionProposalResponse, RawResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return RouteCorrectionProposalResponse{}, RawResponse{}, err
	}
	r, err := c.do(ctx, operation("reviewRouteCorrectionProposal"), nil, nil, body, "application/json", "")
	if err != nil {
		return RouteCorrectionProposalResponse{}, r, err
	}
	v, err := decode[RouteCorrectionProposalResponse](r)
	return v, r, err
}

func (c *Client) ExportWAFEvaluationContext(ctx context.Context, req adminapi.WAFEvaluationContextRequest) (adminapi.WAFEvaluationContext, RawResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return adminapi.WAFEvaluationContext{}, RawResponse{}, err
	}
	r, err := c.do(ctx, operation("exportWAFEvaluationContext"), nil, nil, body, "application/json", "")
	if err != nil {
		return adminapi.WAFEvaluationContext{}, r, err
	}
	out, err := decode[adminapi.WAFEvaluationContext](r)
	return out, r, err
}
