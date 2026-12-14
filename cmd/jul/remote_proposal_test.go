// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"jul/internal/adminapi"
)

func TestRemoteRouteCorrectionProposalCLI(t *testing.T) {
	finding := adminapi.Diagnosis{
		Schema: adminapi.DiagnosisSchemaV1,
		Code:   adminapi.DiagnosisRouteUnexpectedSelection,
		Scope: adminapi.DiagnosisScope{
			Method: "GET", Host: "127.0.0.1:18081", Path: "/api/",
			RequestID: "diag-s1", IntendedTarget: "http://127.0.0.1:18083",
		},
		Target: adminapi.DiagnosisTarget{Kind: "serving", ServingVersion: "ev1:one", BootID: "boot-1", Generation: 1},
	}
	findingPath := filepath.Join(t.TempDir(), "finding.json")
	rawFinding, err := json.Marshal(map[string]any{"command": "diagnose", "ok": true, "diagnosis": finding})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(findingPath, rawFinding, 0o600); err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(t.TempDir(), "admin.token")
	if err := os.WriteFile(tokenPath, []byte("test-proposal-token-32-chars-00000"), 0o600); err != nil {
		t.Fatal(err)
	}

	var actions []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/diagnose/proposal" {
			t.Errorf("wrong operation %s %s", r.Method, r.URL.Path)
		}
		var request adminapi.RouteCorrectionProposalRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		actions = append(actions, request.Action)
		if request.Finding.Scope.RequestID != finding.Scope.RequestID {
			t.Errorf("finding not forwarded: %+v", request.Finding.Scope)
		}
		if request.Action == adminapi.RouteCorrectionProposalExport &&
			(request.BaseVersion != "source-1" || request.Authority == nil ||
				request.Authority.Mode != "file_owned") {
			t.Errorf("export binding missing: %+v", request)
		}
		w.Header().Set("Content-Type", "application/json")
		operation := ""
		state := "reviewed"
		action := adminapi.RouteCorrectionProposalReview
		if request.Action == adminapi.RouteCorrectionProposalExport {
			state, action = "exported", adminapi.RouteCorrectionProposalExport
			operation = `,"operation":{"op":"location_remove","listen":"127.0.0.1:18081","server_names":[],"match_type":"exact","path":"/api/"}`
		}
		_, _ = fmt.Fprintf(w, `{"schema":"jul.route-correction-proposal.v1","action":%q,"state":%q,"finding_code":"route.unexpected_selection","request_id":"diag-s1","target":{"kind":"serving","serving_version":"ev1:one","boot_id":"boot-1","generation":1},"authority":{"config_authority":"file_owned","config_authority_source":"explicit","drift":false},"base_version":"source-1"%s,"assessment":{"valid":true,"summary":"one exact route removal","diff":{"summary":"1 removal","warnings":["Removing route exact /api/"] ,"removals":[{"name":"127.0.0.1:18081 exact /api/","detail":"Remove route"}],"modifications":[{"name":"servers.*.locations.*.match.type","before":"","after":""}]},"lifecycle":{"can_apply_hot":true,"can_stage_restart":true},"sharing":{"requires_acknowledgement":true}},"handoff":"File-owned handoff only."}`,
			action, state, operation)
	}))
	defer ts.Close()

	base := []string{"--endpoint", ts.URL, "--token-file", tokenPath, "--diagnosis-file", findingPath}
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		if code := cmdRemoteProposal(base); code != 0 {
			t.Fatal(code, out.String(), errOut.String())
		}
		text := out.String()
		for _, want := range []string{
			"Route correction: reviewed",
			"Authority: file_owned (explicit), base_version source-1",
			"Native plan: one exact route removal",
			"Warning: Removing route exact /api/",
			"sharing acknowledgement required=true",
			"File-owned handoff only.",
			"Jul did not apply, stage, or reload configuration.",
		} {
			if !strings.Contains(text, want) {
				t.Fatalf("missing %q in:\n%s", want, text)
			}
		}
	})
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		if code := cmdRemoteProposal(append(append([]string{}, base...), "--export", "--json")); code != 0 {
			t.Fatal(code, out.String(), errOut.String())
		}
		var output struct {
			OK    bool `json:"ok"`
			Patch struct {
				BaseVersion string                              `json:"base_version"`
				Ops         []adminapi.RouteCorrectionOperation `json:"ops"`
			} `json:"patch"`
		}
		if err := json.Unmarshal(out.Bytes(), &output); err != nil {
			t.Fatal(err, out.String())
		}
		if !output.OK || output.Patch.BaseVersion != "source-1" ||
			len(output.Patch.Ops) != 1 || output.Patch.Ops[0].Op != "location_remove" ||
			output.Patch.Ops[0].MatchType != "exact" || output.Patch.Ops[0].Path != "/api/" {
			t.Fatalf("export payload: %+v", output)
		}
	})
	if !reflect.DeepEqual(actions, []string{
		adminapi.RouteCorrectionProposalReview,
		adminapi.RouteCorrectionProposalReview,
		adminapi.RouteCorrectionProposalExport,
	}) {
		t.Fatalf("actions = %v", actions)
	}
}

func TestReadProposalFindingRejectsInvalidAndOversizedFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "finding.json")
	if err := os.WriteFile(path, []byte(`{"schema":"wrong"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readProposalFinding(path); err == nil {
		t.Fatal("wrong schema accepted")
	}
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), (64<<10)+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readProposalFinding(path); err == nil {
		t.Fatal("oversized input accepted")
	}
	for _, raw := range []string{
		`not JSON`, `{"diagnosis":{"schema":"wrong"}}`,
	} {
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readProposalFinding(path); err == nil {
			t.Fatalf("invalid finding accepted: %s", raw)
		}
	}
	finding := adminapi.Diagnosis{Schema: adminapi.DiagnosisSchemaV1}
	raw, err := json.Marshal(finding)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := readProposalFinding(path); err != nil || got.Schema != finding.Schema {
		t.Fatalf("direct finding = %+v, %v", got, err)
	}
	if _, err := readProposalFinding(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Fatal("missing finding accepted")
	}
}

func TestRemoteRouteCorrectionProposalRefusesFailedReviewAndExport(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "finding.json")
	if err := os.WriteFile(path, []byte(`{"schema":"jul.diagnosis.v1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenPath, []byte("proposal-error-test-token-0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name        string
		reviewState string
		exportBody  string
		failAction  string
		code        int
	}{
		{name: "blocked review", reviewState: "blocked", code: 4},
		{name: "stale review", failAction: "review", code: 5},
		{name: "stale export", failAction: "export", code: 5},
		{name: "wrong export base", exportBody: `{"state":"exported","base_version":"changed","operation":{"op":"location_remove"}}`, code: 2},
		{name: "missing exported operation", exportBody: `{"state":"exported","base_version":"source-1"}`, code: 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var actions []string
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request adminapi.RouteCorrectionProposalRequest
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
					return
				}
				actions = append(actions, request.Action)
				w.Header().Set("Content-Type", "application/json")
				if request.Action == tt.failAction {
					w.WriteHeader(http.StatusConflict)
					fmt.Fprint(w, `{"error":{"code":"stale_evidence","message":"Run Diagnose again."}}`)
					return
				}
				if request.Action == "export" {
					fmt.Fprint(w, tt.exportBody)
					return
				}
				state := tt.reviewState
				if state == "" {
					state = "reviewed"
				}
				fmt.Fprintf(w, `{"state":%q,"base_version":"source-1","assessment":{"valid":true}}`, state)
			}))
			defer ts.Close()
			withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
				code := cmdRemoteProposal([]string{
					"--endpoint", ts.URL, "--token-file", tokenPath,
					"--diagnosis-file", path, "--export", "--json",
				})
				if code != tt.code {
					t.Fatalf("exit = %d, want %d: %s %s", code, tt.code, out.String(), errOut.String())
				}
				var result struct {
					OK    bool `json:"ok"`
					Patch any  `json:"patch"`
				}
				if err := json.Unmarshal(out.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				if result.OK || result.Patch != nil {
					t.Fatalf("failure exported a successful patch: %s", out.String())
				}
			})
			if (tt.reviewState != "" || tt.failAction == "review") && len(actions) != 1 {
				t.Fatalf("export attempted after failed review: %v", actions)
			}
		})
	}
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		for _, flags := range [][]string{
			{"--endpoint", "http://127.0.0.1:1", "--token-file", tokenPath},
			{"--endpoint", "http://127.0.0.1:1", "--token-file", tokenPath, "--diagnosis-file", filepath.Join(dir, "missing")},
		} {
			if code := cmdRemoteProposal(flags); code != 2 {
				t.Fatalf("missing finding exit = %d: %s %s", code, out.String(), errOut.String())
			}
		}
	})
}
