// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package adminapi

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// MaxFindingProjectionBytes caps the serialized categorical projection.
const MaxFindingProjectionBytes = 4 << 10

const maxFindingEvidence = 8

// FindingProjection is the bounded representation of a native Diagnose finding.
// Its closed fields exclude request and deployment details.
type FindingProjection struct {
	Schema     string            `json:"schema"`
	Code       string            `json:"code"`
	Conclusion string            `json:"conclusion"`
	Freshness  string            `json:"freshness"`
	Evidence   []FindingEvidence `json:"evidence"`
}

// FindingEvidence is one allowlisted categorical fact from a Diagnose result.
type FindingEvidence struct {
	Kind     string `json:"kind"`
	SourceID string `json:"source_id"`
	FactCode string `json:"fact_code"`
}

func findingProjectionBytes(f FindingProjection) (int, error) {
	raw, err := json.Marshal(f)
	if err != nil {
		return 0, err
	}
	return len(raw), nil
}

func validateFindingProjection(f FindingProjection) string {
	if f.Schema != DiagnosisSchemaV1 ||
		!slices.Contains([]string{
			"route.unexpected_selection", "route.indeterminate", "route.selection_observed",
			"upstream.error_observed", "evidence.target_unattributed", "evidence.observation_unavailable",
			"evidence.stale_generation", "evidence.ambiguous", "evidence.inconsistent",
			"evidence.malformed", "evidence.permission_denied", "evidence.limit_reached",
			"target.mismatch", "cache.disabled", "cache.bypass_observed",
			"cache.not_stored_observed", "cache.stored_observed", "cache.reuse_observed",
			"cache.reuse_refused_observed", "cache.no_evidence", DiagnosisTrafficObserved,
		}, f.Code) ||
		!slices.Contains([]string{"observed", "likely", "unknown"}, f.Conclusion) {
		return "finding_invalid"
	}
	if f.Freshness != "current" {
		return "finding_stale"
	}
	if len(f.Evidence) > maxFindingEvidence {
		return "finding_invalid"
	}
	for _, ev := range f.Evidence {
		valid := false
		switch ev.Kind {
		case "simulated":
			valid = (ev.SourceID == "router.explain" &&
				slices.Contains([]string{"route_selection", "route_unavailable"}, ev.FactCode)) ||
				(ev.SourceID == "cache.policy" && ev.FactCode == "cache_policy")
		case "observed":
			valid = (ev.SourceID == "access_log.tail" &&
				slices.Contains([]string{"response_outcome", "upstream_attempt", "upstream_responder",
					"pacing_parent_refusal", "pacing_child_refusal"}, ev.FactCode)) ||
				(ev.SourceID == "cache.decisions" && ev.FactCode == "cache_decision")
		case "unavailable":
			valid = slices.Contains([]string{"router.explain", "access_log.tail", "cache.policy", "cache.decisions"}, ev.SourceID) &&
				ev.FactCode == "unavailable"
		}
		if !valid {
			return "finding_invalid"
		}
	}
	size, err := findingProjectionBytes(f)
	if err != nil || size > MaxFindingProjectionBytes {
		return "finding_invalid"
	}
	return ""
}

// Validate enforces the closed categories and serialized byte limit.
func (f FindingProjection) Validate() error {
	if reason := validateFindingProjection(f); reason != "" {
		return errors.New(reason)
	}
	return nil
}

// ProjectDiagnosis selects and validates only the categorical fields in a current native finding.
func ProjectDiagnosis(d Diagnosis) (FindingProjection, error) {
	if !AllowsDiagnosisHandoff(d.Scope.Question) {
		return FindingProjection{}, errors.New("this diagnosis question does not support Ask Jul handoff")
	}
	if d.Schema != DiagnosisSchemaV1 || d.Freshness.State != "current" {
		return FindingProjection{}, errors.New("finding is stale or invalid; diagnose again")
	}
	finding := FindingProjection{
		Schema:     d.Schema,
		Code:       d.Code,
		Conclusion: d.Conclusion,
		Freshness:  d.Freshness.State,
		Evidence:   make([]FindingEvidence, 0, min(len(d.Evidence), maxFindingEvidence)),
	}
	for _, ev := range d.Evidence {
		if len(finding.Evidence) == maxFindingEvidence {
			break
		}
		if d.Scope.Question == DiagnosisQuestionTraffic && ev.Type == "observed" &&
			ev.Source == "pacing.runtime" && ev.Fact == "pool_sample" && ev.PacingPool != nil {
			continue
		}
		fact := ""
		switch {
		case ev.Type == "unavailable":
			fact = "unavailable"
		case ev.CachePolicy != nil:
			fact = "cache_policy"
		case ev.Decision != nil:
			fact = "cache_decision"
		case ev.Fact == "outcome":
			fact = "response_outcome"
		case ev.Fact == "attempt":
			fact = "upstream_attempt"
		case ev.Fact == "responder":
			fact = "upstream_responder"
		case ev.Traffic != nil:
			traffic := ev.Traffic
			if (traffic.Control == "download_pacing" || traffic.Control == "upload_pacing") && traffic.Decision == "refused" {
				prefix := strings.TrimSuffix(traffic.Control, "_pacing") + "_admission_"
				switch traffic.Reason {
				case prefix + "queue_full", prefix + "timeout", prefix + "unavailable":
					switch traffic.Tier {
					case "parent":
						fact = "pacing_parent_refusal"
					case "child":
						fact = "pacing_child_refusal"
					}
				}
			}
		case ev.Type == "simulated" && ev.Selected != nil:
			fact = "route_selection"
		case ev.Type == "simulated":
			fact = "route_unavailable"
		}
		if fact == "" {
			return FindingProjection{}, errors.New("finding contains unsupported evidence; diagnose again")
		}
		finding.Evidence = append(finding.Evidence, FindingEvidence{
			Kind: ev.Type, SourceID: ev.Source, FactCode: fact,
		})
	}
	if err := finding.Validate(); err != nil {
		return FindingProjection{}, errors.New("finding is invalid; diagnose again")
	}
	return finding, nil
}
