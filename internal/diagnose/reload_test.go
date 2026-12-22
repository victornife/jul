// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package diagnose

import (
	"strings"
	"testing"
	"time"

	"jul/internal/adminapi"
)

func TestDiagnoseReloadDecisionTable(t *testing.T) {
	target := adminapi.DiagnosisTarget{Kind: "serving", ServingVersion: "ev1:current", BootID: "abcdef123456", Generation: 7}
	activated := time.Date(2026, 12, 22, 10, 0, 0, 123, time.UTC)
	scope := adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionReload, ApplyID: "rl_abcdef123456_4"}
	base := adminapi.DiagnosisReload{
		ApplyID: scope.ApplyID, ReceiptAvailable: true, State: "terminal", Terminal: true, Mode: "hot",
		Persisted: true, Published: true, Outcome: adminapi.OutcomeAppliedLive,
		ServingVersion: target.ServingVersion,
	}
	cases := []struct {
		name                  string
		reference             string
		receipt               *adminapi.DiagnosisReload
		target                adminapi.DiagnosisTarget
		code                  string
		conclusion            string
		relation              string
		summaryText           string
		publicationActivation uint64
		stagedVersion         string
	}{
		{name: "applied live current", reference: ReloadReferenceFound, receipt: &base, target: target,
			code: adminapi.DiagnosisReloadOutcomeObserved, conclusion: adminapi.ConclusionObserved, relation: "current", summaryText: "applied_live",
			publicationActivation: 7},
		{name: "fingerprint match without publication evidence", reference: ReloadReferenceFound, receipt: &base, target: target,
			code: adminapi.DiagnosisReloadOutcomeObserved, conclusion: adminapi.ConclusionObserved, relation: "fingerprint_matches", summaryText: "alone does not establish"},
		{name: "same fingerprint after another publication", reference: ReloadReferenceFound, receipt: &base, target: target,
			code: adminapi.DiagnosisReloadHistorical, conclusion: adminapi.ConclusionUnknown, relation: "historical", summaryText: "historical",
			publicationActivation: 5},
		{name: "same generation and fingerprint after another activation", reference: ReloadReferenceFound, receipt: &base, target: target,
			code: adminapi.DiagnosisReloadHistorical, conclusion: adminapi.ConclusionUnknown, relation: "historical", summaryText: "historical",
			publicationActivation: 6},
		{name: "historical receipt", reference: ReloadReferenceFound, receipt: withServingVersion(base, "ev1:old"), target: target,
			code: adminapi.DiagnosisReloadHistorical, conclusion: adminapi.ConclusionUnknown, relation: "historical", summaryText: "historical"},
		{name: "pending", reference: ReloadReferenceFound, receipt: withState(base, "pending", false), target: target,
			code: adminapi.DiagnosisReloadInProgress, conclusion: adminapi.ConclusionUnknown, relation: "not_terminal", summaryText: "provisional"},
		{name: "finalizing", reference: ReloadReferenceFound, receipt: withState(base, "finalizing", false), target: target,
			code: adminapi.DiagnosisReloadInProgress, conclusion: adminapi.ConclusionUnknown, relation: "not_terminal", summaryText: "provisional"},
		{name: "saved not live remains provisional", reference: ReloadReferenceFound, receipt: withOutcome(withState(base, "pending", false), adminapi.OutcomeSavedNotLive), target: target,
			code: adminapi.DiagnosisReloadInProgress, conclusion: adminapi.ConclusionUnknown, relation: "not_terminal", summaryText: "provisional"},
		{name: "degraded current", reference: ReloadReferenceFound, receipt: withOutcome(&base, adminapi.OutcomeAppliedDegraded), target: target,
			code: adminapi.DiagnosisReloadOutcomeObserved, conclusion: adminapi.ConclusionObserved, relation: "current", summaryText: "applied_degraded",
			publicationActivation: 7},
		{name: "no change", reference: ReloadReferenceFound, receipt: withOutcome(withPublished(&base, false), adminapi.OutcomeNoChange), target: target,
			code: adminapi.DiagnosisReloadOutcomeObserved, conclusion: adminapi.ConclusionObserved, relation: "fingerprint_matches", summaryText: "no_change"},
		{name: "not applied", reference: ReloadReferenceFound, receipt: withOutcome(withPublished(&base, false), adminapi.OutcomeNotApplied), target: target,
			code: adminapi.DiagnosisReloadOutcomeObserved, conclusion: adminapi.ConclusionObserved, relation: "fingerprint_matches", summaryText: "not_applied"},
		{name: "staged current", reference: ReloadReferenceFound, receipt: withPendingRestart(withOutcome(&base, adminapi.OutcomeStaged)), target: target,
			code: adminapi.DiagnosisReloadRestartStaged, conclusion: adminapi.ConclusionObserved, relation: "restart_required", summaryText: "not claimed to be serving", stagedVersion: "ev1:stage"},
		{name: "newer different staged candidate", reference: ReloadReferenceFound, receipt: withPendingRestart(withOutcome(&base, adminapi.OutcomeStaged)), target: target,
			code: adminapi.DiagnosisReloadHistorical, conclusion: adminapi.ConclusionUnknown, relation: "historical", summaryText: "different candidate", stagedVersion: "ev1:older"},
		{name: "staged identity missing", reference: ReloadReferenceFound, receipt: withPendingRestart(withOutcome(&base, adminapi.OutcomeStaged)), target: target,
			code: adminapi.DiagnosisObservationUnavailable, conclusion: adminapi.ConclusionUnknown, relation: "unknown", summaryText: "cannot be compared"},
		{name: "missing", reference: ReloadReferenceUnavailable, target: target,
			code: adminapi.DiagnosisObservationUnavailable, conclusion: adminapi.ConclusionUnknown, summaryText: "No retained receipt"},
		{name: "malformed", reference: ReloadReferenceMalformed, target: target,
			code: adminapi.DiagnosisMalformed, conclusion: adminapi.ConclusionUnknown, summaryText: "not a valid"},
		{name: "different boot", reference: ReloadReferenceDifferentBoot, target: target,
			code: adminapi.DiagnosisStaleGeneration, conclusion: adminapi.ConclusionUnknown, summaryText: "another Jul boot"},
		{name: "denied", reference: ReloadReferenceDenied, target: target,
			code: adminapi.DiagnosisPermissionDenied, conclusion: adminapi.ConclusionUnknown, summaryText: "status:read"},
		{name: "request target mismatch", reference: ReloadReferenceTargetMismatch, target: target,
			code: adminapi.DiagnosisTargetMismatch, conclusion: adminapi.ConclusionUnknown, summaryText: "No apply receipt was read"},
		{name: "target changed during read", reference: ReloadReferenceTargetChanged, target: target,
			code: adminapi.DiagnosisStaleGeneration, conclusion: adminapi.ConclusionUnknown, summaryText: "changed during diagnosis"},
		{name: "conflicting publication fields", reference: ReloadReferenceFound,
			receipt: withPublished(&base, false), target: target,
			code: adminapi.DiagnosisInconsistent, conclusion: adminapi.ConclusionUnknown, summaryText: "conflicts"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := DiagnoseReload(ReloadInput{
				Scope: scope, Target: tc.target, Reference: tc.reference, Receipt: tc.receipt,
				EvidenceReads: 2, RecordsRead: boolInt(tc.receipt != nil),
				Activated: activated, CurrentActivation: 7, PublicationActivation: tc.publicationActivation,
				StagedCandidateVersion: tc.stagedVersion,
			})
			if got.Code != tc.code || got.Conclusion != tc.conclusion {
				t.Fatalf("finding code/conclusion = %s/%s, want %s/%s", got.Code, got.Conclusion, tc.code, tc.conclusion)
			}
			if tc.relation != "" && (got.Reload == nil || got.Reload.ServingRelation != tc.relation) {
				t.Fatalf("serving relation = %#v, want %q", got.Reload, tc.relation)
			}
			if tc.summaryText != "" && !contains(got.Summary, tc.summaryText) {
				t.Fatalf("summary %q does not contain %q", got.Summary, tc.summaryText)
			}
			if got.Provenance.Provider != "not_used" || got.Simulation.Intent != "unknown" {
				t.Fatalf("unexpected provider/simulation: %+v", got)
			}
		})
	}
}

func TestDiagnoseReloadIncompleteOrConflictingEvidence(t *testing.T) {
	tests := []struct {
		name     string
		change   func(*ReloadInput)
		code     string
		relation string
	}{
		{"missing receipt", func(in *ReloadInput) { in.Receipt = nil }, adminapi.DiagnosisMalformed, ""},
		{"wrong receipt", func(in *ReloadInput) { in.Receipt.ApplyID = "another" }, adminapi.DiagnosisMalformed, ""},
		{"unavailable receipt", func(in *ReloadInput) { in.Receipt.ReceiptAvailable = false }, adminapi.DiagnosisMalformed, ""},
		{"invalid terminal state", func(in *ReloadInput) { in.Receipt.State = "pending" }, adminapi.DiagnosisMalformed, ""},
		{"missing fingerprint", func(in *ReloadInput) { in.Receipt.ServingVersion = "" }, adminapi.DiagnosisObservationUnavailable, "unknown"},
		{"terminal provisional outcome", func(in *ReloadInput) { in.Receipt.Outcome = adminapi.OutcomeSavedNotLive }, adminapi.DiagnosisInconsistent, ""},
		{"invalid staged receipt", func(in *ReloadInput) { in.Receipt.Outcome = adminapi.OutcomeStaged }, adminapi.DiagnosisInconsistent, ""},
		{"staged status missing", func(in *ReloadInput) {
			in.Receipt.Outcome = adminapi.OutcomeStaged
			in.Receipt.Mode = "stage_restart"
		}, adminapi.DiagnosisObservationUnavailable, "unknown"},
		{"staged status cleared", func(in *ReloadInput) {
			in.Receipt.Outcome = adminapi.OutcomeStaged
			in.Receipt.Mode = "stage_restart"
			in.Receipt.PendingRestart = &adminapi.DiagnosisPendingStage{State: "none"}
		}, adminapi.DiagnosisReloadHistorical, "historical"},
		{"file owned", func(in *ReloadInput) { in.Receipt.Outcome = adminapi.OutcomeOwnedNotServing }, adminapi.DiagnosisObservationUnavailable, "unknown"},
		{"unsupported outcome", func(in *ReloadInput) { in.Receipt.Outcome = "unsupported" }, adminapi.DiagnosisMalformed, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			receipt := adminapi.DiagnosisReload{
				ApplyID: "rl_test", ReceiptAvailable: true, State: "terminal", Terminal: true,
				Persisted: true, Published: true, Outcome: adminapi.OutcomeAppliedLive, ServingVersion: "ev1:current",
			}
			in := ReloadInput{
				Scope: adminapi.DiagnosisScope{ApplyID: receipt.ApplyID}, Reference: ReloadReferenceFound,
				Target: adminapi.DiagnosisTarget{ServingVersion: receipt.ServingVersion}, Receipt: &receipt,
			}
			tt.change(&in)
			got := DiagnoseReload(in)
			if got.Code != tt.code || got.Conclusion != adminapi.ConclusionUnknown {
				t.Fatalf("finding = %s/%s, want %s/unknown", got.Code, got.Conclusion, tt.code)
			}
			if tt.relation != "" && (got.Reload == nil || got.Reload.ServingRelation != tt.relation) {
				t.Fatalf("reload = %+v, want relation %q", got.Reload, tt.relation)
			}
		})
	}
}

func withServingVersion(in adminapi.DiagnosisReload, version string) *adminapi.DiagnosisReload {
	in.ServingVersion = version
	return &in
}

func withState(in adminapi.DiagnosisReload, state string, terminal bool) *adminapi.DiagnosisReload {
	in.State = state
	in.Terminal = terminal
	return &in
}

func withOutcome(in *adminapi.DiagnosisReload, outcome adminapi.ReloadOutcome) *adminapi.DiagnosisReload {
	out := *in
	out.Outcome = outcome
	return &out
}

func withPublished(in *adminapi.DiagnosisReload, published bool) *adminapi.DiagnosisReload {
	out := *in
	out.Published = published
	return &out
}

func withPendingRestart(in *adminapi.DiagnosisReload) *adminapi.DiagnosisReload {
	out := *in
	out.PendingRestart = &adminapi.DiagnosisPendingStage{State: "managed_staged", StagedVersion: "ev1:stage", VersionComparison: "same_context"}
	out.Persisted = true
	out.Mode = "stage_restart"
	return &out
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func contains(s, substr string) bool {
	return strings.Contains(s, substr)
}
