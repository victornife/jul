// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	unsupported.Evidence = []adminapi.DiagnosisEvidence{{Type: "observed", Source: "access_log.tail", Fact: "unknown"}}
	if _, err := findingContextFromDiagnosis(unsupported); err == nil {
		t.Fatal("unknown evidence fact was accepted")
	}
}

func TestFindingContextProjectsNativeEvidenceCategories(t *testing.T) {
	d := adminapi.Diagnosis{
		Schema: adminapi.DiagnosisSchemaV1, Code: adminapi.DiagnosisRouteUnexpectedSelection,
		Conclusion: adminapi.ConclusionLikely, Freshness: adminapi.DiagnosisFreshness{State: "current"},
		Evidence: []adminapi.DiagnosisEvidence{
			{Type: "simulated", Source: "cache.policy", CachePolicy: &adminapi.DiagnosisCachePolicy{}},
			{Type: "observed", Source: "cache.decisions", Decision: &adminapi.DiagnosisCacheDecision{}},
			{Type: "observed", Source: "access_log.tail", Fact: "attempt"},
			{Type: "observed", Source: "access_log.tail", Fact: "responder"},
			{Type: "simulated", Source: "router.explain"},
		},
	}
	finding, err := findingContextFromDiagnosis(d)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"cache_policy", "cache_decision", "upstream_attempt", "upstream_responder", "route_unavailable"} {
		if finding.Evidence[i].FactCode != want {
			t.Errorf("evidence %d = %+v, want %s", i, finding.Evidence[i], want)
		}
	}
}

func TestFindingContextCapsProjectionNotNativeEvidence(t *testing.T) {
	d := adminapi.Diagnosis{
		Schema: adminapi.DiagnosisSchemaV1, Code: adminapi.DiagnosisCacheStoredObserved,
		Conclusion: adminapi.ConclusionObserved, Freshness: adminapi.DiagnosisFreshness{State: "current"},
		Evidence: []adminapi.DiagnosisEvidence{
			{Type: "simulated", Source: "router.explain", Selected: &adminapi.DiagnosisSelection{}},
			{Type: "simulated", Source: "cache.policy", CachePolicy: &adminapi.DiagnosisCachePolicy{}},
		},
	}
	for range 8 {
		d.Evidence = append(d.Evidence, adminapi.DiagnosisEvidence{Type: "observed", Source: "cache.decisions", Decision: &adminapi.DiagnosisCacheDecision{}})
	}
	projection, err := findingContextFromDiagnosis(d)
	if err != nil || len(projection.Evidence) != 8 || len(d.Evidence) != 10 {
		t.Fatalf("projection=%+v native evidence=%d err=%v", projection, len(d.Evidence), err)
	}
}

func TestDiagnoseAskContinuesInteractively(t *testing.T) {
	finding := adminapi.Diagnosis{
		Schema: adminapi.DiagnosisSchemaV1, Code: adminapi.DiagnosisRouteUnexpectedSelection,
		Conclusion: adminapi.ConclusionLikely, Freshness: adminapi.DiagnosisFreshness{State: "current", GenerationActivatedAt: "2026-01-01T00:00:00Z"},
		Summary: "native finding",
		Target:  adminapi.DiagnosisTarget{Kind: "serving", ServingVersion: "ev1:test", BootID: "boot"},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(adminapi.DiagnosisAskJulHandoffHeader, "allowed")
		if err := json.NewEncoder(w).Encode(finding); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("test-diagnose-token-32-chars-00000"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	useAskJulStreams(t, &out, &errOut, strings.NewReader("/new\n/finding clear\n/quit\n"))
	args := []string{"--endpoint", server.URL, "--token-file", token, "--host", "h", "--path", "/", "--ask"}
	if code := cmdRemoteDiagnose(args); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	for _, want := range []string{"native finding", "Diagnose finding attached", "Started a new conversation and detached", "No Diagnose finding is attached"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q: %s", want, out.String())
		}
	}
}

func TestDiagnoseAskDoesNotRepeatEvidenceRead(t *testing.T) {
	finding := adminapi.Diagnosis{
		Schema: adminapi.DiagnosisSchemaV1, Code: adminapi.DiagnosisRouteUnexpectedSelection,
		Conclusion: adminapi.ConclusionLikely, Freshness: adminapi.DiagnosisFreshness{State: "current", GenerationActivatedAt: "2026-01-01T00:00:00Z"},
		Target: adminapi.DiagnosisTarget{Kind: "serving", ServingVersion: "ev1:test", BootID: "boot", Generation: 1},
	}
	var diagnoses, statuses int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(adminapi.DiagnosisAskJulHandoffHeader, "allowed")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/diagnose":
			diagnoses++
			_ = json.NewEncoder(w).Encode(finding)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/status":
			statuses++
			w.Header().Set(adminapi.DiagnosisHandoffGenerationHeader, "1")
			w.Header().Set(adminapi.DiagnosisHandoffActivatedHeader, finding.Freshness.GenerationActivatedAt)
			_ = json.NewEncoder(w).Encode(adminapi.StatusResponse{ServingVersion: "ev1:test", BootID: "boot"})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusNotFound)
		}
	}))
	defer server.Close()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("test-diagnose-token-32-chars-00000"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	useAskJulStreams(t, &out, &errOut, strings.NewReader("What should I check next?\n/quit\n"))
	args := []string{"--endpoint", server.URL, "--token-file", token, "--host", "h", "--path", "/", "--ask"}
	if code := cmdRemoteDiagnose(args); code != 0 || diagnoses != 1 || statuses != 1 {
		t.Fatalf("exit=%d diagnoses=%d statuses=%d stderr=%s stdout=%s", code, diagnoses, statuses, errOut.String(), out.String())
	}
}

func TestAskJulFindingRefusesInvalidFinding(t *testing.T) {
	var out, errOut bytes.Buffer
	useAskJulStreams(t, &out, &errOut, strings.NewReader(""))
	if code := runAskJulFinding(adminapi.Diagnosis{}, ""); code != 2 || !strings.Contains(errOut.String(), "cannot use this finding") {
		t.Fatalf("invalid finding exit %d: %s", code, errOut.String())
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

func TestAskJulFindingRechecksBeforeConfirmation(t *testing.T) {
	runtime, err := askjul.NewOperatorRuntime(askJulSettingsFile(t, `credential_ref = "${env:ASKJUL_PREVIEW_CREDENTIAL}"`))
	if err != nil {
		t.Fatal(err)
	}
	var token string
	oldPreviewed := askJulPreviewed
	askJulPreviewed = func(p askjul.Preview) { token = p.Token }
	t.Cleanup(func() { askJulPreviewed = oldPreviewed })
	lines := newAskJulInputLines()
	out := &askJulAnswerer{typeLine: lines.push, answers: [][]string{{"{code}"}}}
	useAskJulStreams(t, out, io.Discard, strings.NewReader(""))
	checks := 0
	check := func(context.Context, bool) error {
		checks++
		if checks == 2 {
			return errors.New("serving target changed")
		}
		return nil
	}
	ctx := context.WithValue(context.Background(), askJulFindingCheckKey{}, check)
	finding := &askjul.FindingContext{Schema: "jul.diagnosis.v1", Code: "route.selection_observed", Conclusion: "observed", Freshness: "current"}
	result, reviewed, err := askJulRequest(ctx, runtime, runtime.Overview(ctx),
		askjul.Request{Question: "What should I check next?", FindingContext: finding}, true, lines)
	if err == nil || !reviewed || result.ProviderEgress != "not_sent" || checks != 2 || token == "" {
		t.Fatalf("result=%+v reviewed=%t checks=%d token=%q err=%v", result, reviewed, checks, token, err)
	}
	retired := runtime.Confirm(context.Background(), token, "operator-local", true, allowAskJul)
	if retired.ProviderEgress != "not_sent" || retired.Reason != "preview_expired_or_unknown" {
		t.Fatalf("stale review was not retired: %+v", retired)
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
