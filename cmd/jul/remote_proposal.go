// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"jul/internal/adminapi"
	"jul/internal/adminclient"
)

type remoteProposalFlags struct {
	diagnosisFile string
	reviewFile    string
	export        bool
}

func newRemoteProposalFlagSet() (*flag.FlagSet, *remoteCommon, *remoteProposalFlags) {
	fs := flag.NewFlagSet("propose", flag.ContinueOnError)
	common := &remoteCommon{}
	flags := &remoteProposalFlags{}
	fs.StringVar(&flags.diagnosisFile, "diagnosis-file", "", "jul.diagnosis.v1 JSON file from 'jul diagnose --json' (required)")
	fs.StringVar(&flags.reviewFile, "review-file", "", "saved JSON output from 'jul propose --json' (required with --export)")
	fs.BoolVar(&flags.export, "export", false, "revalidate a saved review and print the typed patch handoff; does not apply or stage")
	common.bind(fs)
	return fs, common, flags
}

func cmdRemoteProposal(args []string) int {
	fs, commonPtr, flags := newRemoteProposalFlagSet()
	client, code, ok := parseRemote(fs, args, commonPtr)
	if !ok {
		return code
	}
	common := *commonPtr
	if strings.TrimSpace(flags.diagnosisFile) == "" {
		return renderUsageError(common.json, "propose", "--diagnosis-file is required")
	}
	finding, err := readProposalFinding(flags.diagnosisFile)
	if err != nil {
		return renderUsageError(common.json, "propose", err.Error())
	}

	request := adminapi.RouteCorrectionProposalRequest{
		Action: adminapi.RouteCorrectionProposalReview, Finding: finding,
	}
	if flags.export != (strings.TrimSpace(flags.reviewFile) != "") {
		return renderUsageError(common.json, "propose", "--export and --review-file must be used together")
	}
	if flags.export {
		review, err := readProposalReview(flags.reviewFile, finding)
		if err != nil {
			return renderUsageError(common.json, "propose", err.Error())
		}
		request.Action = adminapi.RouteCorrectionProposalExport
		request.BaseVersion, request.Authority = review.BaseVersion, &review.Authority
	}

	ctx, cancel := remoteContext()
	defer cancel()
	result, raw, err := client.RouteCorrectionProposal(ctx, request)
	if err != nil {
		if errors.Is(err, context.Canceled) && !common.json {
			fmt.Fprintf(stderr, "propose: cancelled before %s completed; nothing was changed.\n", request.Action)
			return 130
		}
		return renderRemoteError(common.json, "propose", err, raw.RequestID)
	}
	if flags.export {
		if result.State != "exported" || result.Operation == nil ||
			result.BaseVersion != request.BaseVersion ||
			result.Authority != *request.Authority ||
			result.Target != finding.Target {
			return renderUsageError(common.json, "propose",
				"the server returned a different export binding; rerun Diagnose and review the proposal again")
		}
		return renderRouteProposal(common.json, result, proposalPatch(result), 0)
	}
	if result.State != "reviewed" || !proposalAssessmentValid(result.Assessment) {
		return renderRouteProposal(common.json, result, nil, 4)
	}
	return renderRouteProposal(common.json, result, nil, 0)
}

func readProposalReview(path string, finding adminapi.Diagnosis) (adminclient.RouteCorrectionProposalResponse, error) {
	var envelope struct {
		Command  string                                      `json:"command"`
		OK       bool                                        `json:"ok"`
		Proposal adminclient.RouteCorrectionProposalResponse `json:"proposal"`
	}
	f, err := os.Open(path)
	if err != nil {
		return envelope.Proposal, fmt.Errorf("cannot open review file: %w", err)
	}
	defer f.Close()
	const maxReviewBytes = 8 << 20
	raw, err := io.ReadAll(io.LimitReader(f, maxReviewBytes+1))
	if err != nil {
		return envelope.Proposal, fmt.Errorf("cannot read review file: %w", err)
	}
	if len(raw) > maxReviewBytes {
		return envelope.Proposal, errors.New("review file exceeds 8 MiB")
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return envelope.Proposal, fmt.Errorf("review file is not valid proposal JSON: %w", err)
	}
	review := envelope.Proposal
	if envelope.Command != "propose" || !envelope.OK ||
		review.Schema != adminapi.RouteCorrectionProposalSchemaV1 ||
		review.Action != adminapi.RouteCorrectionProposalReview || review.State != "reviewed" ||
		review.Operation != nil || !proposalAssessmentValid(review.Assessment) ||
		strings.TrimSpace(review.BaseVersion) == "" ||
		(review.Authority.Mode != "managed" && review.Authority.Mode != "file_owned") {
		return review, errors.New("review file must contain a successful review from 'jul propose --json'")
	}
	if review.Target != finding.Target || review.RequestID != finding.Scope.RequestID || review.FindingCode != finding.Code {
		return review, errors.New("review file belongs to a different diagnosis; review the supplied finding before exporting")
	}
	return review, nil
}

func readProposalFinding(path string) (adminapi.Diagnosis, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return adminapi.Diagnosis{}, fmt.Errorf("cannot read diagnosis file: %w", err)
	}
	if len(raw) > 64<<10 {
		return adminapi.Diagnosis{}, errors.New("diagnosis file exceeds 64 KiB")
	}
	var envelope struct {
		Diagnosis *adminapi.Diagnosis `json:"diagnosis"`
	}
	if err := json.Unmarshal(raw, &envelope); err == nil && envelope.Diagnosis != nil {
		if envelope.Diagnosis.Schema != adminapi.DiagnosisSchemaV1 {
			return adminapi.Diagnosis{}, errors.New("diagnosis file does not contain jul.diagnosis.v1")
		}
		return *envelope.Diagnosis, nil
	}
	var finding adminapi.Diagnosis
	if err := json.Unmarshal(raw, &finding); err != nil {
		return adminapi.Diagnosis{}, fmt.Errorf("diagnosis file is not valid JSON: %w", err)
	}
	if finding.Schema != adminapi.DiagnosisSchemaV1 {
		return adminapi.Diagnosis{}, errors.New("diagnosis file does not contain jul.diagnosis.v1")
	}
	return finding, nil
}

func proposalAssessmentValid(raw json.RawMessage) bool {
	var assessment struct {
		Valid bool `json:"valid"`
	}
	return json.Unmarshal(raw, &assessment) == nil && assessment.Valid
}

func proposalPatchPayload(proposal adminclient.RouteCorrectionProposalResponse) map[string]any {
	if proposal.Operation == nil {
		return nil
	}
	return map[string]any{
		"base_version": proposal.BaseVersion,
		"ops":          []adminapi.RouteCorrectionOperation{*proposal.Operation},
	}
}

func proposalPatch(proposal adminclient.RouteCorrectionProposalResponse) any {
	return proposalPatchPayload(proposal)
}

func renderRouteProposal(jsonOutput bool, proposal adminclient.RouteCorrectionProposalResponse, patch any, code int) int {
	if jsonOutput {
		return writeJSON(map[string]any{
			"command": "propose", "ok": code == 0, "proposal": proposal,
			"patch": patch, "error": nil,
		}, code)
	}
	renderRouteProposalText(stdout, proposal, patch)
	return code
}

func renderRouteProposalText(w io.Writer, proposal adminclient.RouteCorrectionProposalResponse, patch any) {
	var assessment struct {
		Summary string `json:"summary"`
		Valid   bool   `json:"valid"`
		Diff    struct {
			Summary  string   `json:"summary"`
			Warnings []string `json:"warnings"`
			Removals []struct {
				Name   string `json:"name"`
				Detail string `json:"detail"`
			} `json:"removals"`
			Modifications []struct {
				Name   string `json:"name"`
				Before string `json:"before"`
				After  string `json:"after"`
			} `json:"modifications"`
		} `json:"diff"`
		Lifecycle struct {
			CanApplyHot     bool `json:"can_apply_hot"`
			CanStageRestart bool `json:"can_stage_restart"`
		} `json:"lifecycle"`
		Sharing struct {
			RequiresAcknowledgement bool `json:"requires_acknowledgement"`
		} `json:"sharing"`
	}
	if err := json.Unmarshal(proposal.Assessment, &assessment); err != nil {
		fmt.Fprintf(w, "Proposal assessment unavailable: %v\n", err)
		return
	}
	fmt.Fprintf(w, "Route correction: %s (%s)\n", proposal.State, proposal.FindingCode)
	fmt.Fprintf(w, "Request ID: %s\nTarget: serving_version %s, boot_id %s, generation %d\n",
		proposal.RequestID, proposal.Target.ServingVersion, proposal.Target.BootID, proposal.Target.Generation)
	fmt.Fprintf(w, "Authority: %s (%s), base_version %s\n", proposal.Authority.Mode, proposal.Authority.Source, proposal.BaseVersion)
	fmt.Fprintf(w, "Native plan: %s\n", assessment.Summary)
	fmt.Fprintf(w, "Native diff: %s\n", assessment.Diff.Summary)
	for _, warning := range assessment.Diff.Warnings {
		fmt.Fprintf(w, "Warning: %s\n", warning)
	}
	for _, removal := range assessment.Diff.Removals {
		fmt.Fprintf(w, "Removal: %s (%s)\n", removal.Name, removal.Detail)
	}
	fmt.Fprintf(w, "Lifecycle metadata: hot=%t stage_restart=%t; sharing acknowledgement required=%t\n",
		assessment.Lifecycle.CanApplyHot, assessment.Lifecycle.CanStageRestart,
		assessment.Sharing.RequiresAcknowledgement)
	if len(assessment.Diff.Modifications) > 0 {
		fmt.Fprintf(w, "The native diff also lists %d value-free wildcard lifecycle projections for the removed route.\n",
			len(assessment.Diff.Modifications))
	}
	fmt.Fprintln(w, proposal.Handoff)
	if patch != nil {
		raw, err := json.MarshalIndent(patch, "", "  ")
		if err != nil {
			fmt.Fprintf(w, "Patch export unavailable: %v\n", err)
			return
		}
		fmt.Fprintln(w, "Typed patch handoff (preview-only endpoint):")
		fmt.Fprintln(w, string(raw))
	}
	fmt.Fprintln(w, "Jul did not apply, stage, or reload configuration.")
}
