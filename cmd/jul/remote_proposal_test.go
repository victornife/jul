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
				*request.Authority != (adminapi.ProposalAuthority{Mode: "file_owned", Source: "explicit"})) {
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
	reviewPath := filepath.Join(t.TempDir(), "review.json")
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		if code := cmdRemoteProposal(append(append([]string{}, base...), "--json")); code != 0 {
			t.Fatal(code, out.String(), errOut.String())
		}
		if err := os.WriteFile(reviewPath, out.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		if code := cmdRemoteProposal(append(append([]string{}, base...), "--export", "--review-file", reviewPath, "--json")); code != 0 {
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

func TestReadProposalReviewRejectsUnusableFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "review.json")
	finding := adminapi.Diagnosis{Scope: adminapi.DiagnosisScope{RequestID: "different-request"}}
	for _, tt := range []struct {
		name, input, message string
	}{
		{"malformed", `{"command":`, "not valid proposal JSON"},
		{"blocked", `{"command":"propose","ok":false,"proposal":{"state":"blocked"}}`, "successful review"},
		{"different diagnosis", savedProposalReview, "different diagnosis"},
		{"oversized", strings.Repeat("x", (8<<20)+1), "exceeds"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tt.input), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := readProposalReview(path, finding); err == nil || !strings.Contains(err.Error(), tt.message) {
				t.Fatalf("read review: %v, want %q", err, tt.message)
			}
		})
	}
	for _, unavailable := range []string{dir, filepath.Join(dir, "missing.json")} {
		if _, err := readProposalReview(unavailable, finding); err == nil {
			t.Fatalf("accepted unavailable review file %q", unavailable)
		}
	}
}

const savedProposalReview = `{"command":"propose","ok":true,"proposal":{"schema":"jul.route-correction-proposal.v1","action":"review","state":"reviewed","base_version":"source-1","authority":{"config_authority":"file_owned","config_authority_source":"explicit"},"assessment":{"valid":true}}}`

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
	reviewPath := filepath.Join(dir, "review.json")
	if err := os.WriteFile(reviewPath, []byte(savedProposalReview), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name        string
		reviewState string
		exportBody  string
		export      bool
		failure     adminapi.Code
		code        int
	}{
		{name: "blocked review", reviewState: "blocked", code: 4},
		{name: "stale review", failure: adminapi.CodeStaleEvidence, code: 5},
		{name: "source changed since review", export: true, failure: adminapi.CodeStaleBaseVersion, code: 5},
		{name: "authority changed since review", export: true, failure: adminapi.CodeStaleEvidence, code: 5},
		{name: "wrong export base", export: true, exportBody: `{"state":"exported","base_version":"changed","operation":{"op":"location_remove"},"authority":{"config_authority":"file_owned","config_authority_source":"explicit"}}`, code: 2},
		{name: "missing exported operation", export: true, exportBody: `{"state":"exported","base_version":"source-1","authority":{"config_authority":"file_owned","config_authority_source":"explicit"}}`, code: 2},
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
				if request.Action == "export" &&
					(request.BaseVersion != "source-1" || request.Authority == nil ||
						*request.Authority != (adminapi.ProposalAuthority{Mode: "file_owned", Source: "explicit"})) {
					t.Errorf("export did not use the saved review binding: %+v", request)
				}
				if tt.failure != "" {
					w.WriteHeader(http.StatusConflict)
					fmt.Fprintf(w, `{"error":{"code":%q,"message":"Review the proposal again."}}`, tt.failure)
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
				args := []string{
					"--endpoint", ts.URL, "--token-file", tokenPath,
					"--diagnosis-file", path, "--json",
				}
				if tt.export {
					args = append(args, "--export", "--review-file", reviewPath)
				}
				code := cmdRemoteProposal(args)
				if code != tt.code {
					t.Fatalf("exit = %d, want %d: %s %s", code, tt.code, out.String(), errOut.String())
				}
				var result struct {
					OK    bool `json:"ok"`
					Patch any  `json:"patch"`
					Error struct {
						Code adminapi.Code `json:"code"`
					} `json:"error"`
				}
				if err := json.Unmarshal(out.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				if result.OK || result.Patch != nil {
					t.Fatalf("failure exported a successful patch: %s", out.String())
				}
				if tt.failure != "" && result.Error.Code != tt.failure {
					t.Fatalf("error = %q, want %q", result.Error.Code, tt.failure)
				}
			})
			want := adminapi.RouteCorrectionProposalReview
			if tt.export {
				want = adminapi.RouteCorrectionProposalExport
			}
			if !reflect.DeepEqual(actions, []string{want}) {
				t.Fatalf("actions = %v, want only %q", actions, want)
			}
		})
	}
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		for _, flags := range [][]string{
			{"--endpoint", "http://127.0.0.1:1", "--token-file", tokenPath},
			{"--endpoint", "http://127.0.0.1:1", "--token-file", tokenPath, "--diagnosis-file", filepath.Join(dir, "missing")},
			{"--endpoint", "http://127.0.0.1:1", "--token-file", tokenPath, "--diagnosis-file", path, "--export"},
			{"--endpoint", "http://127.0.0.1:1", "--token-file", tokenPath, "--diagnosis-file", path, "--review-file", reviewPath},
		} {
			if code := cmdRemoteProposal(flags); code != 2 {
				t.Fatalf("missing finding exit = %d: %s %s", code, out.String(), errOut.String())
			}
		}
	})
}
