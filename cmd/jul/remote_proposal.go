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
	"path"
	"strings"

	"jul/internal/adminapi"
	"jul/internal/adminclient"
	"jul/internal/config"
)

type remoteProposalFlags struct {
	diagnosisFile  string
	reviewFile     string
	export         bool
	nativeReview   bool
	classifyBenign bool
	recipe         string
	intent         adminapi.ProposalIntent
}

func newRemoteProposalFlagSet() (*flag.FlagSet, *remoteCommon, *remoteProposalFlags) {
	fs := flag.NewFlagSet("propose", flag.ContinueOnError)
	common := &remoteCommon{}
	flags := &remoteProposalFlags{}
	fs.StringVar(&flags.diagnosisFile, "diagnosis-file", "", "jul.diagnosis.v1 JSON file from 'jul diagnose --json' (required)")
	fs.StringVar(&flags.reviewFile, "review-file", "", "saved JSON output from 'jul propose --json' (required with --export)")
	fs.BoolVar(&flags.export, "export", false, "revalidate a saved review and print its typed handoff; does not apply or stage")
	fs.BoolVar(&flags.nativeReview, "native-review", false, "revalidate a saved route-target review at the native handoff; does not approve or apply")
	fs.StringVar(&flags.recipe, "recipe", "", "selective recipe: route_target, http_health_path, route_rate_limit, backend_tls_server_name, grpc_unary_mapping, plugin_revision, or waf_evaluation (omit for S1)")
	fs.BoolVar(&flags.classifyBenign, "classify-benign", false, "classify the observed WAF event as a suspected false positive")
	fs.StringVar(&flags.intent.OwnerReference, "owner-reference", "", "operator-confirmed owner or approval reference")
	fs.StringVar(&flags.intent.Pool, "pool", "", "intended existing pool for route_target")
	fs.StringVar(&flags.intent.Member, "member", "", "exact failed member for http_health_path or backend_tls_server_name")
	fs.StringVar(&flags.intent.ServerName, "server-name", "", "owner-confirmed backend identity for backend_tls_server_name")
	fs.StringVar(&flags.intent.RPC, "rpc", "", "owner-confirmed replacement RPC for grpc_unary_mapping")
	fs.StringVar(&flags.intent.PluginRevision.HistoryID, "history-id", "", "prior managed History snapshot for plugin_revision")
	fs.StringVar(&flags.intent.PluginRevision.Filename, "staged-module", "", "uploaded WASM filename for plugin_revision")
	fs.StringVar(&flags.intent.PluginRevision.Digest, "module-digest", "", "approved SHA-256 module identity for plugin_revision")
	fs.StringVar(&flags.intent.ReadinessPath, "readiness-path", "", "owner-confirmed literal path for http_health_path")
	fs.IntVar(&flags.intent.Rate, "rate", 0, "owner-confirmed positive requests per second for route_rate_limit")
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
	if flags.recipe == "waf_evaluation" {
		if !flags.classifyBenign || flags.export || flags.nativeReview || flags.reviewFile != "" || flags.intent != (adminapi.ProposalIntent{}) {
			return renderUsageError(common.json, "propose", "waf_evaluation requires --classify-benign and does not take patch review or edit flags")
		}
		return exportWAFEvaluationContext(client, common.json, finding)
	}
	if flags.classifyBenign {
		return renderUsageError(common.json, "propose", "--classify-benign requires --recipe waf_evaluation")
	}

	request := adminapi.RouteCorrectionProposalRequest{
		Action: adminapi.RouteCorrectionProposalReview, Finding: finding,
	}
	if flags.export && flags.nativeReview {
		return renderUsageError(common.json, "propose", "--export and --native-review are mutually exclusive")
	}
	if flags.recipe != "" {
		request.Selective = &adminapi.SelectiveProposal{Recipe: flags.recipe, Intent: flags.intent}
	} else if flags.intent != (adminapi.ProposalIntent{}) {
		return renderUsageError(common.json, "propose", "selective intent flags require --recipe")
	}
	if flags.nativeReview && flags.recipe != "" && flags.recipe != adminapi.ProposalRouteTarget {
		return renderUsageError(common.json, "propose", "--native-review is for a saved route_target review")
	}
	bound := flags.export || flags.nativeReview
	if bound != (strings.TrimSpace(flags.reviewFile) != "") {
		return renderUsageError(common.json, "propose", "--export or --native-review must be used with --review-file")
	}
	var saved adminclient.RouteCorrectionProposalResponse
	if bound {
		review, err := readProposalReview(flags.reviewFile, finding)
		if err != nil {
			return renderUsageError(common.json, "propose", err.Error())
		}
		saved = review
		request.Action = adminapi.RouteCorrectionProposalExport
		request.BaseVersion, request.Authority = review.BaseVersion, &review.Authority
		if p := review.Selective; p != nil {
			if request.Selective != nil && (request.Selective.Recipe != p.Recipe || request.Selective.Intent != p.Intent) {
				return renderUsageError(common.json, "propose", "the intent flags differ from the saved review")
			}
			request.Selective = &adminapi.SelectiveProposal{Recipe: p.Recipe, Intent: p.Intent, ReviewID: p.ReviewID}
		} else if request.Selective != nil {
			return renderUsageError(common.json, "propose", "the review file contains an S1 review, not a selective recipe")
		}
		if flags.nativeReview {
			if request.Selective == nil || request.Selective.Recipe != adminapi.ProposalRouteTarget {
				return renderUsageError(common.json, "propose", "--native-review requires a saved route_target review")
			}
			request.Action = adminapi.ProposalNativeReview
		}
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
	if request.Selective != nil {
		return renderSelectiveProposal(common.json, request, result, saved.Selective)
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

func exportWAFEvaluationContext(client *adminclient.Client, jsonMode bool, finding adminapi.Diagnosis) int {
	if finding.Code != adminapi.DiagnosisWAFEventObserved || finding.Scope.Question != adminapi.DiagnosisQuestionWAF ||
		finding.Conclusion != adminapi.ConclusionObserved || len(finding.Evidence) != 1 ||
		finding.Evidence[0].WAF == nil || finding.Evidence[0].WAF.EvaluationScope == "" {
		return renderUsageError(jsonMode, "propose", "a current WAF finding with an exact evaluation scope is required")
	}
	ev := finding.Evidence[0].WAF
	ctx, cancel := remoteContext()
	defer cancel()
	out, raw, err := client.ExportWAFEvaluationContext(ctx, adminapi.WAFEvaluationContextRequest{
		Target: finding.Target, EventID: finding.Scope.EventID, PolicyDigest: ev.PolicyDigest, OperatorBenign: true,
	})
	if err != nil {
		return renderRemoteError(jsonMode, "propose", err, raw.RequestID)
	}
	if out.Schema != adminapi.WAFEvaluationContextSchema || out.Target != finding.Target ||
		out.EventID != finding.Scope.EventID || out.PolicyDigest != ev.PolicyDigest ||
		out.Scope != ev.EvaluationScope || out.ExpiresAt == "" || out.Binding == "" {
		return renderUsageError(jsonMode, "propose", "the server returned a different WAF evaluation scope")
	}
	if jsonMode {
		return writeJSON(map[string]any{"command": "propose", "ok": true, "evaluation_context": out, "error": nil}, 0)
	}
	fmt.Fprintf(stdout, "WAF evaluation context: event %s, scope %s, expires %s\nNo policy or traffic was changed. Use --json to save context for local jul waf evaluate.\n",
		out.EventID, out.Scope, out.ExpiresAt)
	return 0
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
	isSelective := review.Schema == adminapi.SelectiveProposalSchema && review.Selective != nil && review.Selective.ReviewID != ""
	isS1 := review.Schema == adminapi.RouteCorrectionProposalSchemaV1 && review.Selective == nil
	if envelope.Command != "propose" || !envelope.OK || (!isS1 && !isSelective) ||
		review.Action != adminapi.RouteCorrectionProposalReview || review.State != "reviewed" ||
		review.Operation != nil || review.Patch != nil || review.NativeIntent != nil || !proposalAssessmentValid(review.Assessment) ||
		strings.TrimSpace(review.BaseVersion) == "" ||
		(review.Authority.Mode != "managed" && review.Authority.Mode != "file_owned") {
		return review, errors.New("review file must contain a successful review from 'jul propose --json'")
	}
	if review.Target != finding.Target || review.RequestID != finding.Scope.RequestID || review.FindingCode != finding.Code {
		return review, errors.New("review file belongs to a different diagnosis; review the supplied finding before exporting")
	}
	return review, nil
}

func renderSelectiveProposal(jsonOutput bool, request adminapi.RouteCorrectionProposalRequest, result adminclient.RouteCorrectionProposalResponse, saved *adminapi.SelectiveProposalReview) int {
	p := result.Selective
	if result.Schema != adminapi.SelectiveProposalSchema || p == nil ||
		p.Recipe != request.Selective.Recipe || p.Intent != request.Selective.Intent ||
		result.Action != request.Action || result.Target != request.Finding.Target ||
		result.FindingCode != request.Finding.Code || result.RequestID != request.Finding.Scope.RequestID ||
		result.Operation != nil || !proposalAssessmentValid(result.Assessment) {
		return renderUsageError(jsonOutput, "propose", "the server did not return the expected selective assessment; run Diagnose and review again")
	}
	var patch any
	if saved == nil {
		if result.State != "reviewed" || p.ReviewID == "" || result.Patch != nil || result.NativeIntent != nil {
			return renderUsageError(jsonOutput, "propose", "the server did not return a review-only assessment")
		}
	} else {
		if p.ReviewID != saved.ReviewID || result.BaseVersion != request.BaseVersion || result.Authority != *request.Authority ||
			p.Edit != saved.Edit || p.EvidenceExpiresAt != saved.EvidenceExpiresAt {
			return renderUsageError(jsonOutput, "propose", "the server returned a different reviewed binding; run Diagnose and review again")
		}
		if p.Recipe == adminapi.ProposalRouteTarget {
			expected := "exported"
			if request.Action == adminapi.ProposalNativeReview {
				expected = "native_reviewed"
			}
			if result.State != expected || result.Patch != nil || result.NativeIntent == nil ||
				result.NativeIntent.Schema != adminapi.NativeSharingIntentSchema || result.NativeIntent.RouteID != p.Edit.Resource ||
				result.NativeIntent.Pool != p.Intent.Pool || result.NativeIntent.ReviewID != p.ReviewID ||
				result.NativeIntent.BaseVersion != result.BaseVersion || result.NativeIntent.Authority != result.Authority ||
				result.NativeIntent.Target != result.Target || result.NativeIntent.EvidenceExpiry != p.EvidenceExpiresAt ||
				result.NativeIntent.Warning == "" || result.NativeIntent.RetirementBound == "" {
				return renderUsageError(jsonOutput, "propose", "the server did not return a review-only native sharing intent")
			}
		} else {
			if result.State != "exported" || result.Patch == nil || result.NativeIntent != nil {
				return renderUsageError(jsonOutput, "propose", "the server did not return a bound typed patch")
			}
			if p.Recipe == adminapi.ProposalBackendTLSName && (result.Patch.Op != "route_set_backend_tls_server_name" ||
				result.Patch.ServerName != p.Intent.ServerName) {
				return renderUsageError(jsonOutput, "propose", "the server returned a different backend TLS edit")
			}
			if p.Recipe == adminapi.ProposalGRPCUnaryMapping {
				m := result.Patch.UnaryMapping
				if result.Patch.Op != "route_set_grpc_unary_mapping" || m == nil || m.ToRPC != p.Intent.RPC ||
					m.FromRPC != p.Edit.Before || m.Method != request.Finding.Scope.Method || m.Path != request.Finding.Scope.Path ||
					len(p.Evidence) != 1 || p.Evidence[0].GRPC == nil || m.DescriptorSHA256 != p.Evidence[0].GRPC.Descriptor {
					return renderUsageError(jsonOutput, "propose", "the server returned a different unary mapping edit")
				}
			}
			if p.Recipe == adminapi.ProposalPluginRevision {
				op := result.Patch.PluginRevision
				pin, err := config.ParseSHA256Pin(p.Intent.PluginRevision.Digest)
				if result.Patch.Op != "plugin_set_revision" || op == nil ||
					err != nil || pin == "" || op.SHA256 != pin || p.Edit.After != "sha256:"+pin ||
					path.Base(strings.ReplaceAll(op.Path, `\`, "/")) != p.Intent.PluginRevision.Filename ||
					len(p.Evidence) != 1 || p.Evidence[0].Plugin == nil || p.Evidence[0].Plugin.Plugin != op.Name {
					return renderUsageError(jsonOutput, "propose", "the server returned a different plugin revision")
				}
			}
			patch = struct {
				BaseVersion string                                  `json:"base_version"`
				Ops         []adminapi.SelectivePatchOperation      `json:"ops"`
				Review      adminapi.RouteCorrectionProposalRequest `json:"proposal_review"`
			}{result.BaseVersion, []adminapi.SelectivePatchOperation{*result.Patch}, request}
		}
	}
	if jsonOutput {
		return renderRouteProposal(true, result, patch, 0)
	}
	fmt.Fprintf(stdout, "Selective proposal %s: %s\nIntent: operator-confirmed reference %s\n", p.Recipe, result.State, p.Intent.OwnerReference)
	if p.Recipe == adminapi.ProposalBackendTLSName {
		fmt.Fprintf(stdout, "Confirmed backend: %s\n", p.Intent.Member)
	}
	fmt.Fprintf(stdout, "Semantic diff: %s %s: %s -> %s\n", p.Edit.Resource, p.Edit.Field, p.Edit.Before, p.Edit.After)
	fmt.Fprintf(stdout, "Evidence expires: %s\n", p.EvidenceExpiresAt)
	for _, e := range p.Evidence {
		if e.Time != "" {
			fmt.Fprintf(stdout, "Evidence: %s at %s (generation %d)\n", e.Source, e.Time, e.Generation)
		}
	}
	for _, c := range p.RouteConsumers {
		fmt.Fprintf(stdout, "Affected route: %s %s %s %s\n", c.RouteID, c.Listen, c.Match, c.Path)
	}
	fmt.Fprintf(stdout, "Verify: %s\nRecover: %s\n", p.Verification, p.Recovery)
	renderRouteProposalText(stdout, result, patch)
	if result.NativeIntent != nil {
		raw, err := json.MarshalIndent(result.NativeIntent, "", "  ")
		if err != nil {
			return renderUsageError(false, "propose", "could not encode the native intent")
		}
		fmt.Fprintln(stdout, string(raw))
	}
	return 0
}

func readProposalFinding(path string) (adminapi.Diagnosis, error) {
	f, err := os.Open(path)
	if err != nil {
		return adminapi.Diagnosis{}, fmt.Errorf("cannot read diagnosis file: %w", err)
	}
	defer f.Close()
	const maxFindingBytes = 64 << 10
	raw, err := io.ReadAll(io.LimitReader(f, maxFindingBytes+1))
	if err != nil {
		return adminapi.Diagnosis{}, fmt.Errorf("cannot read diagnosis file: %w", err)
	}
	if len(raw) > maxFindingBytes {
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
			Entries                 []struct {
				Reasons         []string `json:"reasons"`
				RetirementBound string   `json:"retirement_bound"`
			} `json:"entries"`
		} `json:"sharing"`
	}
	if err := json.Unmarshal(proposal.Assessment, &assessment); err != nil {
		fmt.Fprintf(w, "Proposal assessment unavailable: %v\n", err)
		return
	}
	if proposal.Selective == nil {
		fmt.Fprintf(w, "Route correction: %s (%s)\n", proposal.State, proposal.FindingCode)
	}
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
	if proposal.Selective == nil {
		if len(assessment.Diff.Modifications) > 0 {
			fmt.Fprintf(w, "The native diff also lists %d value-free wildcard lifecycle projections for the removed route.\n",
				len(assessment.Diff.Modifications))
		}
	} else {
		for _, consumer := range proposal.Selective.RouteConsumers {
			names := strings.Join(consumer.ServerNames, ", ")
			if names == "" {
				names = "(unnamed virtual host)"
			}
			fmt.Fprintf(w, "Pool consumer: %s %s %s; server names: %s", consumer.Listen, consumer.Match, consumer.Path, names)
			if consumer.RouteID != "" {
				fmt.Fprintf(w, "; route ID: %s", consumer.RouteID)
			}
			fmt.Fprintln(w)
		}
		for _, entry := range assessment.Sharing.Entries {
			fmt.Fprintf(w, "Native sharing warning: %s; old-target exchanges retire within %s by default.\n",
				strings.Join(entry.Reasons, "; "), entry.RetirementBound)
		}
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
