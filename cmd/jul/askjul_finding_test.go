// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"jul/internal/adminapi"
	"jul/internal/askjul"
)

func TestFindingContextFromDiagnosisProjectsOnlyAllowlistedValues(t *testing.T) {
	d := adminapi.Diagnosis{
		Schema: adminapi.DiagnosisSchemaV1, Code: adminapi.DiagnosisRouteUnexpectedSelection,
		Conclusion: adminapi.ConclusionLikely, Summary: "private summary",
		Scope: adminapi.DiagnosisScope{
			Method: "GET", Host: "private.example", Path: "/private/",
			RequestID: "private-request-id",
		},
		Target: adminapi.DiagnosisTarget{
			ServingVersion: "private-serving-version", BootID: "private-boot-id",
		},
		Freshness: adminapi.DiagnosisFreshness{State: "current"},
		Evidence: []adminapi.DiagnosisEvidence{
			{
				Type: "simulated", Source: "router.explain",
				Selected: &adminapi.DiagnosisSelection{
					Listen: "private-listener", Match: "/private/", Upstream: "private-upstream",
				},
			},
			{
				Type: "observed", Source: "access_log.tail", Fact: "outcome",
				RequestID: "private-request-id", Host: "private.example", Path: "/private/",
				UpstreamReason: "private-reason",
			},
			{Type: "unavailable", Source: "cache.decisions", Detail: "private detail"},
		},
	}
	finding, err := findingContextFromDiagnosis(d)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(finding)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{
		"private summary", "private.example", "/private/", "private-request-id",
		"private-serving-version", "private-boot-id", "private-listener",
		"private-upstream", "private-reason", "private detail",
	} {
		if strings.Contains(string(raw), private) {
			t.Errorf("projection contains private value %q: %s", private, raw)
		}
	}
	if got := string(raw); got != `{"schema":"jul.diagnosis.v1","code":"route.unexpected_selection","conclusion":"likely","freshness":"current","evidence":[{"kind":"simulated","source_id":"router.explain","fact_code":"route_selection"},{"kind":"observed","source_id":"access_log.tail","fact_code":"response_outcome"},{"kind":"unavailable","source_id":"cache.decisions","fact_code":"unavailable"}]}` {
		t.Fatalf("unexpected projection %s", got)
	}
}

func TestFindingContextFromDiagnosisRejectsStaleOrUnsupportedEvidence(t *testing.T) {
	base := adminapi.Diagnosis{
		Schema: adminapi.DiagnosisSchemaV1, Code: adminapi.DiagnosisRouteUnexpectedSelection,
		Conclusion: adminapi.ConclusionLikely,
		Freshness:  adminapi.DiagnosisFreshness{State: "current"},
	}
	stale := base
	stale.Freshness.State = "stale"
	if _, err := findingContextFromDiagnosis(stale); err == nil {
		t.Fatal("stale finding was accepted")
	}
	unsupported := base
	unsupported.Evidence = []adminapi.DiagnosisEvidence{{Type: "observed", Source: "unknown.source", Fact: "outcome"}}
	if _, err := findingContextFromDiagnosis(unsupported); err == nil {
		t.Fatal("unsupported evidence was accepted")
	}
}

func TestAskJulPreviewShowsFindingProjectionBeforeConsent(t *testing.T) {
	runtime, err := askjul.NewOperatorRuntime(
		askJulSettingsFile(t, `credential_ref = "${env:ASKJUL_PREVIEW_CREDENTIAL}"`),
	)
	if err != nil {
		t.Fatal(err)
	}
	finding := askjul.FindingContext{
		Schema: "jul.diagnosis.v1", Code: "cache.bypass_observed",
		Conclusion: "likely", Freshness: "current",
		Evidence: []askjul.FindingEvidence{
			{Kind: "observed", SourceID: "cache.decisions", FactCode: "cache_decision"},
		},
	}
	preview, result := runtime.PrepareRequest(context.Background(), askjul.Request{
		Question: "What does this cache finding mean?", FindingContext: &finding,
	}, "operator-local")
	if result.Status != "available" || preview.Token == "" {
		t.Fatalf("preview = %+v, result = %+v", preview, result)
	}
	var out bytes.Buffer
	oldStdout := stdout
	stdout = &out
	t.Cleanup(func() { stdout = oldStdout })
	if err := printAskJulPreview(preview); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		"schema jul.diagnosis.v1, code cache.bypass_observed, conclusion likely, freshness current",
		"observed · cache.decisions · cache_decision",
		"Exact question: What does this cache finding mean?",
	} {
		if !strings.Contains(out.String(), expected) {
			t.Errorf("preview omitted %q:\n%s", expected, out.String())
		}
	}
	if strings.Contains(out.String(), "ASKJUL_PREVIEW_CREDENTIAL") ||
		strings.Contains(out.String(), "Send this request?") {
		t.Fatal("preview exposed credential material or implicitly asked consent")
	}
}

func TestAskJulFindingHandoffOnNonTTYWritesNoPrompt(t *testing.T) {
	previous := askJulTerminal
	askJulTerminal = func() bool { return false }
	t.Cleanup(func() { askJulTerminal = previous })
	var out, errOut bytes.Buffer
	oldStdout, oldStderr := stdout, stderr
	stdout, stderr = &out, &errOut
	t.Cleanup(func() { stdout, stderr = oldStdout, oldStderr })
	code := runAskJulFinding(adminapi.Diagnosis{
		Schema: adminapi.DiagnosisSchemaV1, Code: adminapi.DiagnosisRouteUnexpectedSelection,
		Conclusion: adminapi.ConclusionLikely,
		Freshness:  adminapi.DiagnosisFreshness{State: "current"},
	}, "")
	if code != 2 || !strings.Contains(errOut.String(), "requires an interactive terminal") ||
		strings.Contains(out.String(), "Send this request?") {
		t.Fatalf("non-terminal handoff code=%d stdout=%s stderr=%s", code, out.String(), errOut.String())
	}
}
