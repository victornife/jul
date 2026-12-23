// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package diagnose

import (
	"net/url"
	"time"

	"jul/internal/adminapi"
)

const (
	ReloadReferenceFound          = "found"
	ReloadReferenceMalformed      = "malformed"
	ReloadReferenceUnavailable    = "unavailable"
	ReloadReferenceDifferentBoot  = "different_boot"
	ReloadReferenceDenied         = "denied"
	ReloadReferenceTargetMismatch = "target_mismatch"
	ReloadReferenceTargetChanged  = "target_changed"
	ReloadReferenceLimitReached   = "limit_reached"
)

// ReloadInput contains one exact managed-apply receipt and an independent
// current serving snapshot. The classifier performs no reads or mutations.
type ReloadInput struct {
	Scope                  adminapi.DiagnosisScope
	Target                 adminapi.DiagnosisTarget
	Authority              string
	AuthoritySource        string
	AuthorityState         string
	Activated              time.Time
	Now                    time.Time
	Reference              string
	Receipt                *adminapi.DiagnosisReload
	PublicationActivation  uint64
	CurrentActivation      uint64
	StagedCandidateVersion string
	EvidenceReads          int
	RecordsRead            int
	BytesRead              int
}

// DiagnoseReload classifies an exact managed-apply receipt against the
// current serving identity. It never substitutes a process-global latest
// event for the requested ID.
func DiagnoseReload(in ReloadInput) adminapi.Diagnosis {
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	d := adminapi.Diagnosis{
		Schema:      adminapi.DiagnosisSchemaV1,
		Code:        adminapi.DiagnosisObservationUnavailable,
		Conclusion:  adminapi.ConclusionUnknown,
		Summary:     "The exact apply outcome could not be established.",
		Scope:       in.Scope,
		Simulation:  adminapi.DiagnosisSimulation{Intent: "unknown"},
		Attribution: "not_applicable",
		Target:      in.Target,
		Evidence:    []adminapi.DiagnosisEvidence{},
		Freshness: adminapi.DiagnosisFreshness{
			ObservedAt: adminapi.Timestamp(now),
			State:      "unknown",
		},
		Provenance: adminapi.DiagnosisProvenance{
			Producer:      "jul",
			EvidenceReads: in.EvidenceReads,
			RecordsRead:   in.RecordsRead,
			BytesRead:     in.BytesRead,
			Provider:      "not_used",
		},
		NextCheck: reloadNextCheck(in.Scope.ApplyID, in.Reference != ReloadReferenceMalformed),
	}
	if !in.Activated.IsZero() {
		d.Freshness.GenerationActivatedAt = adminapi.Timestamp(in.Activated)
	}
	if in.Target.BootID != "" && in.Target.ServingVersion != "" {
		d.Freshness.State = "current"
	}

	switch in.Reference {
	case ReloadReferenceTargetMismatch:
		d.Code = adminapi.DiagnosisTargetMismatch
		d.Summary = "The supplied serving target is no longer current. No apply receipt was read."
		return d
	case ReloadReferenceTargetChanged:
		d.Code = adminapi.DiagnosisStaleGeneration
		d.Summary = "The serving target changed during diagnosis. No apply receipt is disclosed."
		d.Freshness.State = "stale"
		return d
	case ReloadReferenceDenied:
		d.Code = adminapi.DiagnosisPermissionDenied
		d.Summary = "Current status:read authorization is required to join the apply receipt to serving status."
		d.Target = adminapi.DiagnosisTarget{}
		d.Freshness.State = "unknown"
		d.Evidence = append(d.Evidence, adminapi.DiagnosisEvidence{
			Type: "unavailable", Source: "managed_apply.ledger",
			Detail: "The current principal is not authorized to read this evidence.",
		})
		return d
	case ReloadReferenceMalformed:
		d.Code = adminapi.DiagnosisMalformed
		d.Summary = "The apply ID is not a valid native managed-apply reference."
		d.Evidence = append(d.Evidence, adminapi.DiagnosisEvidence{
			Type: "unavailable", Source: "managed_apply.ledger",
			Detail: "No ledger lookup was made because the reference is malformed.",
		})
		return d
	case ReloadReferenceDifferentBoot:
		d.Code = adminapi.DiagnosisStaleGeneration
		d.Summary = "The apply ID belongs to another Jul boot; its process-local receipt cannot establish the current serving outcome."
		d.Freshness.State = "stale"
		d.Evidence = append(d.Evidence, adminapi.DiagnosisEvidence{
			Type: "unavailable", Source: "managed_apply.ledger",
			Detail: "The exact receipt is outside the current boot-scoped ledger.",
		})
		return d
	case ReloadReferenceUnavailable:
		d.Code = adminapi.DiagnosisObservationUnavailable
		d.Summary = "No retained receipt is available for this apply ID; it may have expired, been evicted, or never existed."
		if in.Authority != "" {
			d.Reload = &adminapi.DiagnosisReload{
				ApplyID: in.Scope.ApplyID, ReceiptAvailable: false, State: "unavailable",
				ServingRelation: "unknown", CurrentAuthority: in.Authority,
				AuthoritySource: in.AuthoritySource, AuthorityState: in.AuthorityState,
			}
			if in.Authority == "file_owned" {
				d.Summary = "No managed-apply receipt is available, and current authority is file_owned. The current serving target is shown separately; disk state cannot prove which file-owned reload occurred."
				d.NextCheck.Confirm = "Confirm which file and owner-controlled reload workflow ran, then use current status to verify what serves. Jul has no exact managed receipt for this file-owned reload."
				d.NextCheck.Jul = []adminapi.DiagnosisNativeCheck{
					{CLI: "jul status --json", API: "GET /api/v1/status", Permission: "status:read", Purpose: "Read the current serving identity; this does not prove which file-owned reload produced it."},
				}
			}
		}
		d.Evidence = append(d.Evidence, adminapi.DiagnosisEvidence{
			Type: "unavailable", Source: "managed_apply.ledger",
			Detail: "The exact ID was not present in the process-local managed-apply ledger.",
		})
		return d
	case ReloadReferenceLimitReached:
		d.Code = adminapi.DiagnosisLimitReached
		d.Summary = "The reload diagnosis reached its duration budget before it could safely join the exact receipt to current status."
		d.Freshness.State = "unknown"
		d.NextCheck.Confirm = "Retry this exact apply ID and compare it with a fresh current status read."
		return d
	case ReloadReferenceFound:
	default:
		d.Code = adminapi.DiagnosisMalformed
		d.Summary = "The apply reference could not be classified safely."
		return d
	}

	if in.Receipt == nil || in.Receipt.ApplyID != in.Scope.ApplyID {
		d.Code = adminapi.DiagnosisMalformed
		d.Summary = "The ledger did not return the exact requested apply receipt."
		return d
	}
	receipt := *in.Receipt
	if !receipt.ReceiptAvailable {
		d.Code = adminapi.DiagnosisMalformed
		d.Summary = "The exact receipt projection is missing its availability marker."
		return d
	}
	d.Reload = &receipt
	if receipt.FailedPhase == "preflight" && receipt.ServingRelation == "not_published" &&
		receipt.Terminal && !receipt.Persisted && !receipt.Published && receipt.PluginFailure != nil {
		d.Code = "reload.preflight_rejected"
		d.Conclusion = adminapi.ConclusionObserved
		d.Freshness.State = "current"
		d.Summary = "Managed preflight rejected the candidate module before persistence or publication. This is not a failure of a serving guest."
		d.NextCheck.Confirm = "Review the candidate module, and verify the serving generation independently."
		d.Evidence = append(d.Evidence, adminapi.DiagnosisEvidence{
			Type: "observed", Source: "managed_apply.preflight", Fact: "candidate_plugin_rejected",
		})
		return d
	}
	d.Evidence = append(d.Evidence, adminapi.DiagnosisEvidence{
		Type: "observed", Source: "managed_apply.ledger", Fact: "apply_receipt",
		Detail: "The exact apply ID was read from the native process-local ledger.",
	})
	d.Evidence = append(d.Evidence, adminapi.DiagnosisEvidence{
		Type: "observed", Source: "runtime.status", Fact: "serving_status",
		Detail: "The current serving identity was read independently from the live runtime snapshot.",
	})
	if receipt.PendingRestart != nil {
		d.Evidence = append(d.Evidence, adminapi.DiagnosisEvidence{
			Type: "observed", Source: "config.pending_restart", Fact: "pending_restart",
			Detail: "Current status reports " + receipt.PendingRestart.State + ".",
		})
	}

	if !receipt.Terminal {
		receipt.ServingRelation = "not_terminal"
		d.Reload = &receipt
		d.Code = adminapi.DiagnosisReloadInProgress
		d.Summary = "The exact apply is still " + receipt.State + "; its reload outcome is provisional and does not yet prove what is serving."
		if receipt.Outcome == adminapi.OutcomeSavedNotLive {
			d.Summary = "The exact apply is saved_not_live: persistence is recorded, but the live reload outcome remains provisional and does not prove what is serving."
		}
		d.Conclusion = adminapi.ConclusionUnknown
		d.Freshness.State = "current"
		d.NextCheck.Confirm = "Re-read this exact apply ID after its published deadline, then compare its terminal serving fingerprint with the current status. Do not substitute the global latest apply."
		return d
	}
	if receipt.State != "terminal" {
		d.Code = adminapi.DiagnosisMalformed
		d.Summary = "The apply receipt has an invalid lifecycle state."
		return d
	}

	switch receipt.Outcome {
	case adminapi.OutcomeAppliedLive, adminapi.OutcomeAppliedDegraded,
		adminapi.OutcomeNoChange, adminapi.OutcomeNotApplied:
		if !validTerminalReload(receipt) {
			d.Code = adminapi.DiagnosisInconsistent
			d.Summary = "The terminal apply receipt conflicts with its native reload outcome fields."
			return d
		}
		if receipt.ServingVersion == "" || in.Target.ServingVersion == "" {
			receipt.ServingRelation = "unknown"
			d.Reload = &receipt
			d.Code = adminapi.DiagnosisObservationUnavailable
			d.Summary = "The receipt records " + string(receipt.Outcome) + ", but its serving fingerprint cannot be compared with the current serving identity."
			return d
		}
		publicationKnown := receipt.Published && in.PublicationActivation != 0 && in.CurrentActivation != 0
		if receipt.ServingVersion != in.Target.ServingVersion ||
			(publicationKnown && in.PublicationActivation != in.CurrentActivation) {
			receipt.ServingRelation = "historical"
			d.Reload = &receipt
			d.Code = adminapi.DiagnosisReloadHistorical
			d.Summary = "The exact receipt records " + string(receipt.Outcome) + ", but its serving identity is no longer current. Treat this receipt as historical."
			d.NextCheck.Confirm = "Use the current serving_version and boot_id below for what serves now; inspect the exact newer apply receipt or restart evidence separately."
			return d
		}
		receipt.ServingRelation = "fingerprint_matches"
		if publicationKnown {
			receipt.ServingRelation = "current"
		}
		d.Reload = &receipt
		d.Code = adminapi.DiagnosisReloadOutcomeObserved
		d.Conclusion = adminapi.ConclusionObserved
		d.Freshness.State = "current"
		d.Summary = reloadOutcomeSummary(receipt.Outcome)
		if receipt.ServingRelation == "fingerprint_matches" {
			d.Summary += " The matching fingerprint alone does not establish that this operation's publication is current."
		}
		return d
	case adminapi.OutcomeSavedNotLive:
		d.Code = adminapi.DiagnosisInconsistent
		d.Summary = "The ledger marks this receipt terminal while its outcome is saved_not_live; re-read native status because that outcome is provisional by contract."
		return d
	case adminapi.OutcomeStaged:
		if receipt.Mode != "stage_restart" || !receipt.Persisted {
			d.Code = adminapi.DiagnosisInconsistent
			d.Summary = "The staged outcome is missing its native stage mode or persistence confirmation."
			return d
		}
		if receipt.PendingRestart == nil {
			receipt.ServingRelation = "unknown"
			d.Reload = &receipt
			d.Code = adminapi.DiagnosisObservationUnavailable
			d.Summary = "The apply receipt says a restart was staged, but no current pending-restart status was available to confirm it."
			return d
		}
		if receipt.PendingRestart.State != "managed_staged" {
			receipt.ServingRelation = "historical"
			d.Reload = &receipt
			d.Code = adminapi.DiagnosisReloadHistorical
			d.Summary = "The apply receipt records a staged restart, but current native status no longer reports managed_staged."
			return d
		}
		if in.StagedCandidateVersion == "" || receipt.PendingRestart.StagedVersion == "" ||
			receipt.PendingRestart.VersionComparison != "same_context" {
			receipt.ServingRelation = "unknown"
			d.Reload = &receipt
			d.Code = adminapi.DiagnosisObservationUnavailable
			d.Summary = "A managed restart is staged, but the exact receipt's staged candidate cannot be compared with the current pending candidate."
			return d
		}
		if in.StagedCandidateVersion != receipt.PendingRestart.StagedVersion {
			receipt.ServingRelation = "historical"
			d.Reload = &receipt
			d.Code = adminapi.DiagnosisReloadHistorical
			d.Summary = "The exact receipt staged a different candidate from the one currently pending; treat the receipt as historical."
			return d
		}
		receipt.ServingRelation = "restart_required"
		d.Reload = &receipt
		d.Code = adminapi.DiagnosisReloadRestartStaged
		d.Conclusion = adminapi.ConclusionObserved
		d.Summary = "The exact receipt's staged candidate fingerprint matches the current managed pending candidate; this does not prove which stage operation is current, and the staged configuration is not claimed to be serving."
		return d
	case adminapi.OutcomeOwnedNotServing:
		receipt.ServingRelation = "unknown"
		d.Reload = &receipt
		d.Code = adminapi.DiagnosisObservationUnavailable
		d.Summary = "The receipt says Jul does not own this configuration; it cannot establish a managed reload outcome."
		return d
	default:
		d.Code = adminapi.DiagnosisMalformed
		d.Summary = "The apply receipt contains an unsupported native outcome."
		return d
	}
}

func validTerminalReload(receipt adminapi.DiagnosisReload) bool {
	switch receipt.Outcome {
	case adminapi.OutcomeAppliedLive, adminapi.OutcomeAppliedDegraded:
		return receipt.Published && receipt.Persisted
	case adminapi.OutcomeNoChange, adminapi.OutcomeNotApplied:
		return !receipt.Published
	default:
		return false
	}
}

func reloadOutcomeSummary(outcome adminapi.ReloadOutcome) string {
	switch outcome {
	case adminapi.OutcomeAppliedLive:
		return "The exact apply receipt records applied_live, and its serving fingerprint matches the current serving status."
	case adminapi.OutcomeAppliedDegraded:
		return "The exact apply receipt records applied_degraded, and its serving fingerprint matches the current serving status; inspect the subsystem outcomes before treating the change as healthy."
	case adminapi.OutcomeNoChange:
		return "The exact apply receipt records no_change: Jul did not publish a new serving generation, and the serving fingerprint still matches. Persisted metadata or source bytes may differ."
	case adminapi.OutcomeNotApplied:
		return "The exact apply receipt records not_applied, and the prior serving fingerprint still matches current status."
	default:
		return "The exact apply receipt and current serving status match."
	}
}

func reloadNextCheck(applyID string, includeApplyRead bool) adminapi.DiagnosisNextCheck {
	next := adminapi.DiagnosisNextCheck{
		Confirm: "Compare the exact managed-apply receipt with the independently-read serving status.",
		Jul: []adminapi.DiagnosisNativeCheck{
			{CLI: "jul status --json", API: "GET /api/v1/status", Permission: "status:read", Purpose: "Read the current boot and effective serving fingerprint."},
		},
		Docs: "docs/reload-semantics.md#two-states-applied-vs-serving",
	}
	if includeApplyRead && applyID != "" {
		escaped := url.PathEscape(applyID)
		next.Jul = append([]adminapi.DiagnosisNativeCheck{{
			CLI:        "jul status --apply-id " + applyID + " --json",
			API:        "GET /api/v1/config/applies/" + escaped,
			Permission: "status:read",
			Purpose:    "Read this exact apply receipt; never substitute a latest-apply summary.",
		}}, next.Jul...)
	}
	return next
}
