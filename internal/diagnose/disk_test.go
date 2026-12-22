// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package diagnose

import (
	"testing"

	"jul/internal/adminapi"
)

func TestDiagnoseDiskComparesRoutingRatherThanConfigurationVersions(t *testing.T) {
	source := &adminapi.DiagnosisSelection{
		Listen: "127.0.0.1:8080", MatchType: "prefix", Match: "/api/",
		Action: "proxy", Upstream: "api", RouteID: "api-route",
	}
	serving := *source
	for _, tc := range []struct {
		name       string
		serving    *adminapi.DiagnosisSelection
		relation   string
		code       string
		conclusion string
	}{
		{
			name: "same route despite source revision", serving: &serving,
			relation: "route_equivalent", code: adminapi.DiagnosisRouteSelectionObserved,
			conclusion: adminapi.ConclusionObserved,
		},
		{
			name: "different selected backend",
			serving: &adminapi.DiagnosisSelection{
				Listen: "127.0.0.1:8080", MatchType: "exact", Match: "/api/",
				Action: "proxy", Upstream: "portal",
			},
			relation: "route_divergent", code: adminapi.DiagnosisFileActiveDivergence,
			conclusion: adminapi.ConclusionObserved,
		},
		{
			name: "different selected virtual host",
			serving: func() *adminapi.DiagnosisSelection {
				copy := *source
				copy.ServerNames = []string{"other.example"}
				return &copy
			}(),
			relation: "route_divergent", code: adminapi.DiagnosisFileActiveDivergence,
			conclusion: adminapi.ConclusionObserved,
		},
		{
			name: "different stable route identity",
			serving: func() *adminapi.DiagnosisSelection {
				copy := *source
				copy.RouteID = "another-route"
				return &copy
			}(),
			relation: "route_divergent", code: adminapi.DiagnosisFileActiveDivergence,
			conclusion: adminapi.ConclusionObserved,
		},
		{
			name: "different route coordinates without stable IDs",
			serving: func() *adminapi.DiagnosisSelection {
				copy := *source
				copy.LocationIndex = 1
				copy.RouteID = ""
				return &copy
			}(),
			relation: "route_divergent", code: adminapi.DiagnosisFileActiveDivergence,
			conclusion: adminapi.ConclusionObserved,
		},
		{
			name: "same stable route moved behind unrelated location",
			serving: func() *adminapi.DiagnosisSelection {
				copy := *source
				copy.RouteID = "api-route"
				copy.LocationIndex = 4
				return &copy
			}(),
			relation: "route_equivalent", code: adminapi.DiagnosisRouteSelectionObserved,
			conclusion: adminapi.ConclusionObserved,
		},
		{
			name: "both deterministically reject", serving: nil,
			relation: "route_equivalent", code: adminapi.DiagnosisRouteSelectionObserved,
			conclusion: adminapi.ConclusionObserved,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			servingSimulation := Simulation{Determinate: true, Selected: tc.serving}
			sourceSelection := source
			if tc.name == "both deterministically reject" {
				sourceSelection = nil
			}
			d := DiagnoseDisk(DiskInput{
				Scope:     adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionDisk, Method: "GET", Host: "example.test", Path: "/api/"},
				Reference: DiskReferenceCompared,
				Authority: "managed", Source: adminapi.ProvenanceSavedConfiguration,
				SourceVersion: "base:source", ServingBaseVersion: "base:serving",
				SourceSimulation:  Simulation{Determinate: true, Selected: sourceSelection},
				ServingSimulation: servingSimulation,
			})
			if d.Code != tc.code || d.Conclusion != tc.conclusion || d.Disk == nil || d.Disk.Relation != tc.relation {
				t.Fatalf("diagnosis = %+v", d)
			}
			if d.Disk.SourceVersion != "base:source" || d.Disk.ServingBaseVersion != "base:serving" {
				t.Fatalf("raw source and serving revisions were not kept distinct: %+v", d.Disk)
			}
		})
	}
}

func TestDiagnoseDiskKeepsUnprovenComparisonsUnknown(t *testing.T) {
	selected := &adminapi.DiagnosisSelection{Listen: "127.0.0.1:8080", MatchType: "prefix", Match: "/", Action: "proxy", Target: "REDACTED"}
	for _, tc := range []struct {
		name      string
		reference string
		source    Simulation
		serving   Simulation
		code      string
		relation  string
	}{
		{
			name:      "source depends on unevaluated predicate",
			reference: DiskReferenceCompared,
			source:    Simulation{Selected: selected, Indeterminate: []string{"match.headers"}, Determinate: false},
			serving:   Simulation{Selected: selected, Determinate: true},
			code:      adminapi.DiagnosisObservationUnavailable, relation: "unknown",
		},
		{
			name:      "redacted target is not compared",
			reference: DiskReferenceCompared,
			source:    Simulation{Selected: selected, Determinate: true, TargetRedacted: true},
			serving:   Simulation{Selected: selected, Determinate: true},
			code:      adminapi.DiagnosisObservationUnavailable, relation: "unknown",
		},
		{
			name:      "source loader unavailable",
			reference: DiskReferenceUnavailable,
			code:      adminapi.DiagnosisObservationUnavailable, relation: "unknown",
		},
		{
			name:      "serving target changed while reading",
			reference: DiskReferenceTargetChanged,
			code:      adminapi.DiagnosisStaleGeneration,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := DiagnoseDisk(DiskInput{
				Scope:            adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionDisk},
				Reference:        tc.reference,
				Source:           adminapi.ProvenanceConfigurationSource,
				Authority:        "file_owned",
				SourceSimulation: tc.source, ServingSimulation: tc.serving,
			})
			if d.Code != tc.code {
				t.Fatalf("code = %q, want %q (%s)", d.Code, tc.code, d.Summary)
			}
			if tc.relation != "" && (d.Disk == nil || d.Disk.Relation != tc.relation) {
				t.Fatalf("disk comparison = %+v, want relation %q", d.Disk, tc.relation)
			}
			if tc.reference == DiskReferenceTargetChanged && d.Disk != nil {
				t.Fatalf("stale comparison disclosed selection: %+v", d.Disk)
			}
		})
	}
}
