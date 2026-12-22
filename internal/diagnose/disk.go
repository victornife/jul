// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package diagnose

import (
	"slices"
	"time"

	"jul/internal/adminapi"
)

const (
	DiskReferenceCompared       = "compared"
	DiskReferenceUnavailable    = "unavailable"
	DiskReferenceTargetMismatch = "target_mismatch"
	DiskReferenceTargetChanged  = "target_changed"
	DiskReferenceLimitReached   = "limit_reached"
)

// DiskInput contains one configured source and one pinned serving simulation.
// The classifier performs no reads or mutations.
type DiskInput struct {
	Scope              adminapi.DiagnosisScope
	Target             adminapi.DiagnosisTarget
	Authority          string
	Source             string
	SourceVersion      string
	ServingBaseVersion string
	SourceSimulation   Simulation
	ServingSimulation  Simulation
	Activated          time.Time
	Now                time.Time
	Reference          string
	EvidenceReads      int
	CanRollbackPreview bool
}

// DiagnoseDisk compares the route selected by the configured source with the
// route selected by a pinned serving snapshot. It compares routing outcomes,
// never raw configuration fingerprints.
func DiagnoseDisk(in DiskInput) adminapi.Diagnosis {
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	d := adminapi.Diagnosis{
		Schema:      adminapi.DiagnosisSchemaV1,
		Conclusion:  adminapi.ConclusionUnknown,
		Summary:     "The configured-source and serving route selections could not be compared.",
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
			Provider:      "not_used",
		},
		NextCheck: adminapi.DiagnosisNextCheck{
			Confirm: "Read the current serving identity and retry the disk comparison.",
			Jul: []adminapi.DiagnosisNativeCheck{
				{CLI: "jul status --json", API: "GET /api/v1/status", Permission: "status:read", Purpose: "Confirm the current serving target."},
			},
		},
	}
	if !in.Activated.IsZero() {
		d.Freshness.GenerationActivatedAt = adminapi.Timestamp(in.Activated)
	}

	switch in.Reference {
	case DiskReferenceTargetMismatch:
		d.Code = adminapi.DiagnosisTargetMismatch
		d.Summary = "The supplied serving target is no longer current. No configured source was read."
		return d
	case DiskReferenceTargetChanged:
		d.Code = adminapi.DiagnosisStaleGeneration
		d.Summary = "The source, authority, or serving target changed during diagnosis. No comparison is claimed."
		d.Freshness.State = "stale"
		return d
	case DiskReferenceLimitReached:
		d.Code = adminapi.DiagnosisLimitReached
		d.Summary = "The disk diagnosis reached its duration budget before the source and serving selections could be safely compared."
		d.NextCheck.Confirm = "Retry the same request against the current serving target."
		return d
	case DiskReferenceUnavailable, "":
		d.Code = adminapi.DiagnosisObservationUnavailable
		d.Disk = &adminapi.DiagnosisDisk{
			Relation: "unknown", Source: in.Source, ConfigAuthority: in.Authority,
			SourceState: "unavailable", ServingState: "unknown",
		}
		d.Summary = "The configured source could not be read and verified; no route comparison is claimed."
		return d
	case DiskReferenceCompared:
	default:
		d.Code = adminapi.DiagnosisMalformed
		d.Summary = "The disk comparison evidence could not be classified safely."
		return d
	}

	d.Freshness.State = "current"
	d.Disk = &adminapi.DiagnosisDisk{
		Relation: "unknown", Source: in.Source, ConfigAuthority: in.Authority,
		SourceVersion: in.SourceVersion, ServingBaseVersion: in.ServingBaseVersion,
		SourceSelection:  in.SourceSimulation.Selected,
		ServingSelection: in.ServingSimulation.Selected,
		SourceState:      diskSimulationState(in.SourceSimulation),
		ServingState:     diskSimulationState(in.ServingSimulation),
	}
	if !in.SourceSimulation.Determinate || !in.ServingSimulation.Determinate ||
		in.SourceSimulation.TargetRedacted || in.ServingSimulation.TargetRedacted {
		d.Code = adminapi.DiagnosisObservationUnavailable
		d.Summary = "At least one route selection is indeterminate or its target is redacted; no divergence is claimed."
		return d
	}

	if sameSelection(in.SourceSimulation.Selected, in.ServingSimulation.Selected) {
		d.Code = adminapi.DiagnosisRouteSelectionObserved
		d.Conclusion = adminapi.ConclusionObserved
		d.Disk.Relation = "route_equivalent"
		d.Summary = "The configured source and current serving snapshot select the same route for this request."
		d.NextCheck.Confirm = "If you expected a different route, verify the host, path, listener, method, and current serving status."
	} else {
		d.Code = adminapi.DiagnosisFileActiveDivergence
		d.Conclusion = adminapi.ConclusionObserved
		d.Disk.Relation = "route_divergent"
		d.Summary = "The configured source and current serving snapshot select different routes for this request."
		if in.Authority == "managed" && in.CanRollbackPreview {
			d.NextCheck.Confirm = "Review the exact retained pre-regression revision in Configuration History before previewing a rollback."
			d.NextCheck.Jul = append(d.NextCheck.Jul, adminapi.DiagnosisNativeCheck{
				API: "/api/v1/config/history/{id}/diff", Permission: "history:rollback and config:raw",
				Purpose: "Preview the selected retained revision against the current configuration; this does not execute a rollback.",
			})
		} else if in.Authority == "managed" {
			d.NextCheck.Confirm = "Ask a holder of history:rollback and config:raw to preview the exact retained pre-regression revision in Configuration History."
		} else {
			d.NextCheck.Confirm = "Review the configured source with its owner and use the owner-controlled publication workflow; this diagnosis makes no change."
		}
	}
	return d
}

func diskSimulationState(sim Simulation) string {
	if !sim.Determinate || sim.TargetRedacted {
		return "indeterminate"
	}
	if sim.Selected == nil {
		return "no_match"
	}
	return "selected"
}

func sameSelection(a, b *adminapi.DiagnosisSelection) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if a.RouteID != "" && a.RouteID == b.RouteID {
		return a.Listen == b.Listen && slices.Equal(a.ServerNames, b.ServerNames) &&
			a.MatchType == b.MatchType && a.Match == b.Match &&
			a.Action == b.Action && a.Target == b.Target && a.Upstream == b.Upstream
	}
	return a.Listen == b.Listen && slices.Equal(a.ServerNames, b.ServerNames) &&
		a.ServerIndex == b.ServerIndex && a.LocationIndex == b.LocationIndex &&
		a.RouteID == b.RouteID && a.MatchType == b.MatchType && a.Match == b.Match &&
		a.Action == b.Action && a.Target == b.Target && a.Upstream == b.Upstream
}
