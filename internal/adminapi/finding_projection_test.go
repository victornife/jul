// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package adminapi

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestProjectDiagnosisBoundsAndRedactsNativeEvidence(t *testing.T) {
	finding := Diagnosis{
		Schema: DiagnosisSchemaV1, Code: DiagnosisCacheStoredObserved, Conclusion: ConclusionObserved,
		Freshness: DiagnosisFreshness{State: "current"}, Summary: "private summary",
		Scope:  DiagnosisScope{Host: "private host", Path: "/private", RequestID: "private ID"},
		Target: DiagnosisTarget{Kind: "serving", BootID: "private boot", ServingVersion: "private version"},
		Evidence: []DiagnosisEvidence{
			{Type: "simulated", Source: "router.explain", Selected: &DiagnosisSelection{Listen: "private listener"}},
			{Type: "simulated", Source: "router.explain", Detail: "private detail"},
			{Type: "simulated", Source: "cache.policy", CachePolicy: &DiagnosisCachePolicy{}},
			{Type: "observed", Source: "cache.decisions", Decision: &DiagnosisCacheDecision{}},
			{Type: "observed", Source: "access_log.tail", Fact: "outcome"},
			{Type: "observed", Source: "access_log.tail", Fact: "attempt"},
			{Type: "observed", Source: "access_log.tail", Fact: "responder"},
			{Type: "unavailable", Source: "cache.decisions", Detail: "private explanation"},
			{Type: "observed", Source: "unsupported"},
		},
	}
	projected, err := ProjectDiagnosis(finding)
	if err != nil {
		t.Fatal(err)
	}
	want := []FindingEvidence{
		{"simulated", "router.explain", "route_selection"},
		{"simulated", "router.explain", "route_unavailable"},
		{"simulated", "cache.policy", "cache_policy"},
		{"observed", "cache.decisions", "cache_decision"},
		{"observed", "access_log.tail", "response_outcome"},
		{"observed", "access_log.tail", "upstream_attempt"},
		{"observed", "access_log.tail", "upstream_responder"},
		{"unavailable", "cache.decisions", "unavailable"},
	}
	if !slices.Equal(projected.Evidence, want) || projected.Code != finding.Code ||
		projected.Schema != finding.Schema || projected.Conclusion != finding.Conclusion || projected.Freshness != "current" {
		t.Fatalf("unexpected projection: %+v", projected)
	}
	raw, err := json.Marshal(projected)
	if err != nil || len(raw) > 4096 || strings.Contains(string(raw), "private") {
		t.Fatalf("unbounded or unredacted projection: %s (%v)", raw, err)
	}
	projected.Evidence = append(projected.Evidence, want[0])
	if err := projected.Validate(); err == nil {
		t.Fatal("accepted a submitted projection with nine evidence entries")
	}
}

func TestProjectDiagnosisRejectsInvalidAndStaleFindings(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Diagnosis)
		want string
	}{
		{"schema", func(d *Diagnosis) { d.Schema = "other" }, "stale or invalid"},
		{"stale", func(d *Diagnosis) { d.Freshness.State = "stale" }, "stale or invalid"},
		{"code", func(d *Diagnosis) { d.Code = "private" }, "is invalid"},
		{"unsupported evidence", func(d *Diagnosis) { d.Evidence[0].Fact = "private" }, "unsupported evidence"},
		{"invalid tuple", func(d *Diagnosis) { d.Evidence[0].Source = "cache.decisions" }, "is invalid"},
		{"upstream route fallback", func(d *Diagnosis) { d.Scope.Question = DiagnosisQuestionUpstream }, "does not support"},
		{"waf route fallback", func(d *Diagnosis) { d.Scope.Question = DiagnosisQuestionWAF }, "does not support"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := Diagnosis{
				Schema: DiagnosisSchemaV1, Code: DiagnosisRouteSelectionObserved, Conclusion: ConclusionObserved,
				Freshness: DiagnosisFreshness{State: "current"},
				Evidence:  []DiagnosisEvidence{{Type: "observed", Source: "access_log.tail", Fact: "outcome"}},
			}
			tc.edit(&d)
			if _, err := ProjectDiagnosis(d); err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private") {
				t.Fatalf("wanted bounded %q error, got %v", tc.want, err)
			}
		})
	}
	if err := (FindingProjection{
		Schema: DiagnosisSchemaV1, Code: DiagnosisRouteSelectionObserved, Conclusion: ConclusionObserved, Freshness: "stale",
	}).Validate(); err == nil || err.Error() != "finding_stale" {
		t.Fatalf("received %v for stale projection", err)
	}
}

func TestProjectDiagnosisCategorizesPacingTierWithoutRequestDetails(t *testing.T) {
	finding := Diagnosis{
		Schema: DiagnosisSchemaV1, Code: DiagnosisTrafficObserved, Conclusion: ConclusionObserved,
		Freshness: DiagnosisFreshness{State: "current"},
		Scope:     DiagnosisScope{Question: DiagnosisQuestionTraffic, RequestID: "private-request"},
		Evidence: []DiagnosisEvidence{{
			Type: "observed", Source: "access_log.tail",
			Traffic: &DiagnosisTrafficDecision{
				Control: "download_pacing", Decision: "refused", Tier: "child",
				Direction: "download", Pool: "private-pool", Reason: "download_admission_queue_full",
			},
		}, {
			Type: "observed", Source: "pacing.runtime", Fact: "pool_sample", Time: "private-sample-time",
			PacingPool: &DiagnosisPacingPool{Direction: "download", Pool: "private-pool", ReservedDemandReadyEvents: 18271},
		}},
	}
	projected, err := ProjectDiagnosis(finding)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(projected)
	if err != nil || len(projected.Evidence) != 1 ||
		projected.Evidence[0].FactCode != "pacing_child_refusal" ||
		strings.Contains(string(raw), "private") || strings.Contains(string(raw), "18271") ||
		strings.Contains(string(raw), "download_admission_queue_full") {
		t.Fatalf("projection retained details or lost tier: %s (%v)", raw, err)
	}
	decision := finding.Evidence[0].Traffic
	decision.Reason, decision.Tier = "download_transition", "parent"
	if projected, err := ProjectDiagnosis(finding); err == nil {
		t.Fatalf("publication refusal was offered as a budget finding: %+v", projected)
	}
}
