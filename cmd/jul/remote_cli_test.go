// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/adminclient"
)

func writeRemoteCandidate(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "candidate.toml")
	if err := os.WriteFile(p, []byte("[global]\nworkers = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func withRemoteOutput(t *testing.T, fn func(out, errOut *bytes.Buffer)) {
	t.Helper()
	oldOut, oldErr := stdout, stderr
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	stdout, stderr = out, errOut
	defer func() { stdout, stderr = oldOut, oldErr }()
	fn(out, errOut)
}

func statusJSON(authority, state string) string {
	return fmt.Sprintf(`{"api_version":"v1","config_authority":%q,"config_authority_source":"explicit","config_state":%q,"drift":{"detected":false},"pending_restart":{"pending":false,"discard_available":false},"boot_id":"boot","ledger_retention":{"min_terminal_records":512,"min_age_seconds":3600,"policy":"evict_after_both"}}`, authority, state)
}

func TestRemoteDispatchSurface(t *testing.T) {
	for _, cmd := range []string{"plan", "diff", "apply", "stage", "status", "rollback", "export", "diagnostics"} {
		handled, _ := dispatchRemoteSubcommand([]string{cmd, "--endpoint", "http://127.0.0.1:1"})
		if !handled {
			t.Fatalf("%s not handled", cmd)
		}
	}
	if handled, _ := dispatchRemoteSubcommand([]string{"doctor"}); handled {
		t.Fatal("local doctor captured by remote dispatcher")
	}
}

func TestRemotePlanAndDiffJSON(t *testing.T) {
	candidate := writeRemoteCandidate(t)
	expected, _ := os.ReadFile(candidate)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/config/plan", func(w http.ResponseWriter, r *http.Request) {
		got, _ := io.ReadAll(r.Body)
		if !bytes.Equal(got, expected) {
			t.Fatal("candidate bytes changed")
		}
		io.WriteString(w, `{"ok":true,"base_version":"base","valid":true,"validation_errors":[],"lint":[],"diff":{"changes":[]},"lifecycle":{}}`)
	})
	mux.HandleFunc("/api/v1/config/history/h1/diff", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"base_version":"base","changes":[]}`)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	for _, args := range [][]string{
		{"--endpoint", ts.URL, "--config", candidate, "--json"},
		{"--endpoint", ts.URL, "--history-id", "h1", "--json"},
	} {
		withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
			var code int
			if strings.Contains(strings.Join(args, " "), "history-id") {
				code = cmdRemoteDiff(args)
			} else {
				code = cmdRemotePlan(args)
			}
			if code != 0 || errOut.Len() != 0 || !json.Valid(out.Bytes()) {
				t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
			}
		})
	}
}

func TestRemoteStatusAndApplyLookup(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/status", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, statusJSON("managed", "managed_clean"))
	})
	mux.HandleFunc("/api/v1/config/applies/a1", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"api_version":"v1","apply_id":"a1","state":"terminal","terminal":true,"outcome":"applied_live","ok":true,"restored":false,"degraded":[],"boot_id":"boot"}`)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		if code := cmdRemoteStatus([]string{"--endpoint", ts.URL}); code != 0 ||
			!strings.Contains(out.String(), "managed_clean") ||
			!strings.Contains(out.String(), "inspection: unavailable") {
			t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
		}
	})
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		if code := cmdRemoteStatus([]string{"--endpoint", ts.URL, "--apply-id", "a1", "--json"}); code != 0 || !strings.Contains(out.String(), `"apply_id":"a1"`) {
			t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
		}
	})
}

func TestRemoteStatusPrintsInspectionConfiguredAndEffectiveLimits(t *testing.T) {
	payload := strings.TrimSuffix(statusJSON("file_owned", "clean"), "}") +
		`,"inspection":{"configured":{"mode":"enforce","max_buffered_bytes":268435456,"max_response_header_bytes":65536,"max_concurrent_evaluations":0,"evaluation_queue_timeout":"1s","body_timeout":"60s"},` +
		`"effective":{"mode":"enforce","max_buffered_bytes":268435456,"max_response_header_bytes":65536,"max_concurrent_evaluations":4,"evaluation_queue_timeout":"1s","body_timeout":"60s"},` +
		`"usage":{"base_bytes":16384,"buffer_bytes":0,"waf_state_bytes":0},"active_leases":1,"active_evaluations":0,"waiting_evaluations":0,"draining":false,"request_path_integration":"partial","base_charge_bytes":16384,"base_charge_scope":"governor lease/context scaffolding only; excludes request buffers and process memory","plugin_guest_reserved_bytes":16777216,"plugin_guest_capacity_limit_bytes":1073741824,"plugin_guest_failed_teardowns":64,"plugin_guest_admission_blocked_reason":"unresolved_teardowns","plugin_guest_live_instances":1,"plugin_guest_max_instances":64,"plugin_guest_actual_bytes_state":"unavailable_engine_measurement","plugin_guest_reservation_scope":"logical managed-instance capacity; excludes engine-internal retained references and is not RSS/heap"}}`
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/status", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, payload)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		if code := cmdRemoteStatus([]string{"--endpoint", ts.URL}); code != 0 {
			t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
		}
		for _, want := range []string{
			"inspection: mode=enforce byte_limit=268435456B response_header_accounting_ceiling=65536B slots=0 (effective 4)",
			"evaluations=0 waiting=0",
			"request_path_integration=partial",
			"inspection guest capacity: reserved=16777216B limit=1073741824B live_instances=1 max_instances=64 actual_memory=unavailable_engine_measurement",
			"inspection guest admission: failed_teardowns=64 blocked_reason=unresolved_teardowns",
			"inspection guest reservation scope: logical managed-instance capacity; excludes engine-internal retained references",
			"inspection base charge: 16384B",
			"inspection single-request minimum: unavailable",
			"inspection audit charge: unavailable",
			"inspection audit output: unavailable",
		} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("status output missing %q:\n%s", want, out)
			}
		}
	})
}

func TestRemoteStatusMarksMissingGuestCapacityAsUnavailable(t *testing.T) {
	payload := strings.TrimSuffix(statusJSON("file_owned", "clean"), "}") +
		`,"inspection":{"configured":{},"effective":{},"usage":{},"active_leases":0,"active_evaluations":0,"waiting_evaluations":0,"draining":false,"request_path_integration":"partial"}}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, payload)
	}))
	defer ts.Close()

	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		if code := cmdRemoteStatus([]string{"--endpoint", ts.URL}); code != 0 {
			t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
		}
		for _, want := range []string{
			"inspection guest capacity: reserved=unavailable limit=unavailable live_instances=unavailable max_instances=unavailable actual_memory=unavailable",
			"inspection guest admission: failed_teardowns=unavailable blocked_reason=unavailable",
			"inspection guest reservation scope: unavailable",
		} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("status output missing %q:\n%s", want, out)
			}
		}
	})
}

func TestRemoteStatusReportsSingleRequestMinimum(t *testing.T) {
	for _, tc := range []struct {
		name, fields, want string
	}{
		{"route", `"minimum_request_bytes":4096,"minimum_request_route":"servers[0]"`, "4096B (limiting route: servers[0]; not a concurrency or process-memory recommendation)"},
		{"restricted", `"minimum_request_bytes":4096`, "4096B (limiting route: unavailable or restricted;"},
		{"no routes", `"minimum_request_bytes":0`, "no inspected routes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := strings.TrimSuffix(statusJSON("file_owned", "clean"), "}") +
				`,"inspection":{"configured":{},"effective":{},"usage":{},` + tc.fields + `}}`
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, payload)
			}))
			defer ts.Close()
			withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
				if code := cmdRemoteStatus([]string{"--endpoint", ts.URL}); code != 0 ||
					!strings.Contains(out.String(), "inspection single-request minimum: "+tc.want) {
					t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
				}
			})
		})
	}
}

func TestRemoteStatusReportsRetainedAuditOutput(t *testing.T) {
	payload := strings.TrimSuffix(statusJSON("file_owned", "clean"), "}") +
		`,"inspection":{"configured":{},"effective":{},"usage":{"audit_bytes":2048},` +
		`"audit_output":{"in_flight_calls":2,"abandoned_calls":1,"abandoned_bytes":1024,"max_calls":64,"max_bytes":8192,"drops":3}}}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, payload)
	}))
	defer ts.Close()
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		if code := cmdRemoteStatus([]string{"--endpoint", ts.URL}); code != 0 {
			t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
		}
		for _, want := range []string{
			"inspection audit charge: 2048B",
			"inspection audit output: in_flight=2 abandoned=1 abandoned_bytes=1024B max_calls=64 byte_threshold=8192B governor_drops_since_start=3 (excludes formatter and writer failures;",
		} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("status output missing %q:\n%s", want, out)
			}
		}
	})
}

func TestRemoteStatusReportsIncompleteAuditOutputAsUnavailable(t *testing.T) {
	payload := strings.TrimSuffix(statusJSON("file_owned", "clean"), "}") +
		`,"inspection":{"configured":{},"effective":{},"usage":{},"audit_output":{"abandoned_calls":1}}}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, payload)
	}))
	defer ts.Close()
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		if code := cmdRemoteStatus([]string{"--endpoint", ts.URL}); code != 0 ||
			!strings.Contains(out.String(), "inspection audit output: unavailable") {
			t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
		}
	})
}

func mutationServer(t *testing.T, outcome string, degraded bool) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/status", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, statusJSON("managed", "managed_clean"))
	})
	mux.HandleFunc("/api/v1/config/apply", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Idempotency-Key") == "" {
			t.Error("missing idempotency key")
		}
		deg := "[]"
		if degraded {
			deg = `[{"kind":"baseline_error","message":"bounded"}]`
		}
		fmt.Fprintf(w, `{"api_version":"v1","apply_id":"a1","state":"terminal","terminal":true,"ok":true,"outcome":%q,"restored":false,"degraded":%s,"boot_id":"boot"}`, outcome, deg)
	})
	return httptest.NewServer(mux)
}

func TestApplyStageAndDegradedExitCodes(t *testing.T) {
	candidate := writeRemoteCandidate(t)
	cases := []struct {
		name, outcome string
		cmd           func([]string) int
		want          int
	}{
		{"live", "applied_live", cmdRemoteApply, 0},
		{"no change", "no_change", cmdRemoteApply, 0},
		{"stage", "staged", cmdRemoteStage, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts := mutationServer(t, tc.outcome, false)
			defer ts.Close()
			withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
				code := tc.cmd([]string{"--endpoint", ts.URL, "--config", candidate, "--base-version", "base", "--idempotency-key", "stable-key-123", "--json"})
				if code != tc.want || !json.Valid(out.Bytes()) {
					t.Fatalf("code=%d want=%d out=%s err=%s", code, tc.want, out, errOut)
				}
			})
		})
	}
	ts := mutationServer(t, "applied_live", true)
	defer ts.Close()
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		code := cmdRemoteApply([]string{"--endpoint", ts.URL, "--config", candidate, "--base-version", "base", "--idempotency-key", "stable-key-456", "--json"})
		if code != 4 {
			t.Fatalf("degraded exit=%d out=%s err=%s", code, out, errOut)
		}
	})
}

func TestNoChangeTerminalCopy(t *testing.T) {
	candidate := writeRemoteCandidate(t)
	ts := mutationServer(t, "no_change", false)
	defer ts.Close()
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		code := cmdRemoteApply([]string{"--endpoint", ts.URL, "--config", candidate, "--base-version", "base", "--idempotency-key", "stable-key-no-change"})
		if code != 0 || !strings.Contains(out.String(), "already effective; no runtime generation change") {
			t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
		}
	})
}

func TestApplyPollsSavedNotLiveUntilTerminal(t *testing.T) {
	candidate := writeRemoteCandidate(t)
	polls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/status", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, statusJSON("managed", "managed_clean"))
	})
	mux.HandleFunc("/api/v1/config/apply", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, `{"api_version":"v1","apply_id":"a1","state":"finalizing","terminal":false,"outcome":"saved_not_live","degraded":[],"boot_id":"boot"}`)
	})
	mux.HandleFunc("/api/v1/config/applies/a1", func(w http.ResponseWriter, _ *http.Request) {
		polls++
		if polls == 1 {
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, `{"api_version":"v1","apply_id":"a1","state":"finalizing","terminal":false,"outcome":"saved_not_live","degraded":[],"boot_id":"boot"}`)
			return
		}
		io.WriteString(w, `{"api_version":"v1","apply_id":"a1","state":"terminal","terminal":true,"outcome":"applied_live","ok":true,"degraded":[],"boot_id":"boot"}`)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		code := cmdRemoteApply([]string{"--endpoint", ts.URL, "--config", candidate, "--base-version", "base", "--idempotency-key", "stable-key-789", "--poll-timeout", "2s", "--json"})
		if code != 0 || polls < 2 {
			t.Fatalf("code=%d polls=%d out=%s err=%s", code, polls, out, errOut)
		}
	})
}

func TestRemoteAPIErrorExitClassesAndJSON(t *testing.T) {
	cases := []struct {
		code adminapi.Code
		want int
	}{
		{adminapi.CodeValidationFailed, 1},
		{adminapi.CodeInvalidRequest, 2},
		{adminapi.CodeStaleBaseVersion, 5},
		{adminapi.CodeStaleEvidence, 5},
		{adminapi.CodeConfigAuthorityRO, 6},
		{adminapi.CodeForbidden, 7},
		{adminapi.CodeRateLimited, 8},
		{adminapi.CodeInternalError, 9},
	}
	for _, tc := range cases {
		t.Run(string(tc.code), func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(adminapi.Envelope{Error: adminapi.Body{Code: tc.code, Message: "bounded", RequestID: "REQ"}})
			}))
			defer ts.Close()
			withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
				code := cmdRemoteStatus([]string{"--endpoint", ts.URL, "--json"})
				if code != tc.want || errOut.Len() != 0 || !json.Valid(out.Bytes()) {
					t.Fatalf("code=%d want=%d out=%s err=%s", code, tc.want, out, errOut)
				}
			})
		})
	}
}

func TestTokenSentinelNeverAppearsInCLIOutput(t *testing.T) {
	const secret = "SENTINEL_TOKEN_SHOULD_NEVER_APPEAR"
	t.Setenv("JUL_TOKEN", secret)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret {
			t.Error("token not injected")
		}
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(adminapi.Envelope{Error: adminapi.Body{Code: adminapi.CodeUnauthenticated, Message: "credential rejected", RequestID: "REQ"}})
	}))
	defer ts.Close()
	for _, jsonMode := range []bool{false, true} {
		withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
			args := []string{"--endpoint", ts.URL}
			if jsonMode {
				args = append(args, "--json")
			}
			_ = cmdRemoteStatus(args)
			if strings.Contains(out.String()+errOut.String(), secret) {
				t.Fatal("secret leaked")
			}
		})
	}
}

func TestExportDiagnosticsRollbackAndAdoption(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/config/export", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"api_version":"v1","config":{"admin":{"token":"[redacted]"}}}`)
	})
	mux.HandleFunc("/api/v1/status", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, statusJSON("managed", "managed_clean"))
	})
	mux.HandleFunc("/api/v1/capabilities", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"api_version":"v1","config_schema_version":1,"endpoints":[],"exit_codes":[],"boot_id":"boot","ledger_retention":{"policy":"evict_after_both"}}`)
	})
	mux.HandleFunc("/api/v1/config/history/h1/diff", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"base_version":"base","changes":[]}`)
	})
	mux.HandleFunc("/api/v1/config/rollback", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["id"] != "h1" || body["base_version"] != "base" {
			t.Errorf("rollback body=%v", body)
		}
		io.WriteString(w, `{"api_version":"v1","apply_id":"r1","state":"terminal","terminal":true,"ok":true,"outcome":"applied_live","degraded":[],"boot_id":"boot"}`)
	})
	mux.HandleFunc("/api/v1/config/adopt-external/preview", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"ok":true,"origin":"drift","observed_digest":"deadbeef","base_version":"base","restart_required":false}`)
	})
	mux.HandleFunc("/api/v1/config/adopt-external", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["observed_digest"] != "deadbeef" || body["confirm"] != true {
			t.Errorf("adopt body=%v", body)
		}
		io.WriteString(w, `{"api_version":"v1","apply_id":"ad1","state":"terminal","terminal":true,"ok":true,"outcome":"applied_live","degraded":[],"boot_id":"boot"}`)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	commands := []func() int{
		func() int { return cmdRemoteExport([]string{"--endpoint", ts.URL, "--json"}) },
		func() int { return cmdRemoteDiagnostics([]string{"--endpoint", ts.URL, "--json"}) },
		func() int {
			return cmdRemoteRollback([]string{"--endpoint", ts.URL, "--history-id", "h1", "--idempotency-key", "rollback-key-1", "--json"})
		},
		func() int {
			return cmdRemoteApply([]string{"--endpoint", ts.URL, "--adopt-external", "--base-version", "base", "--idempotency-key", "adoption-key-1", "--json"})
		},
	}
	for _, command := range commands {
		withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
			if code := command(); code != 0 || errOut.Len() != 0 || !json.Valid(out.Bytes()) {
				t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
			}
		})
	}
}

func TestAdoptionPrintsPreviewWarningsBeforeSubmitting(t *testing.T) {
	for _, tt := range []struct {
		name string
		body string
		json bool
	}{
		{"diff-human", `{"diff":{"warnings":["pacing fence"]}}`, false},
		{"diff-json", `{"diff":{"warnings":["pacing fence"]}}`, true},
		{"lint-human", `{"lint":[{"severity":"warning","summary":"pacing fence"}]}`, false},
		{"lint-json", `{"lint":[{"severity":"warning","summary":"pacing fence"}]}`, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
				mux := http.NewServeMux()
				mux.HandleFunc("/api/v1/config/adopt-external/preview", func(w http.ResponseWriter, _ *http.Request) {
					io.WriteString(w, `{"ok":true,"observed_digest":"digest","base_version":"base",`+tt.body[1:])
				})
				mux.HandleFunc("/api/v1/status", func(w http.ResponseWriter, _ *http.Request) {
					io.WriteString(w, statusJSON("managed", "managed_clean"))
				})
				mux.HandleFunc("/api/v1/config/adopt-external", func(w http.ResponseWriter, _ *http.Request) {
					if !strings.Contains(errOut.String(), "pacing fence") {
						t.Error("warning was not shown before adoption")
					}
					io.WriteString(w, `{"api_version":"v1","apply_id":"ad1","state":"terminal","terminal":true,"ok":true,"outcome":"applied_live","degraded":[],"boot_id":"boot"}`)
				})
				ts := httptest.NewServer(mux)
				defer ts.Close()
				client, err := adminclient.New(adminclient.Config{Endpoint: ts.URL})
				if err != nil {
					t.Fatal(err)
				}
				if code := runAdoption(client, remoteCommon{json: tt.json}, "base", "adoption-key-1", "hot", time.Second); code != 0 {
					t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
				}
				if tt.json && !json.Valid(out.Bytes()) {
					t.Fatalf("invalid JSON output: %s", out)
				}
			})
		})
	}
}

func TestRemoteUsageFailuresAreMachineReadable(t *testing.T) {
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		if code := cmdRemoteApply([]string{"--endpoint", "http://127.0.0.1:1", "--json"}); code != 2 || !json.Valid(out.Bytes()) {
			t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
		}
	})
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		if code := cmdRemoteStatus([]string{"--endpoint", "http://example.com", "--json"}); code != 2 || !json.Valid(out.Bytes()) {
			t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
		}
	})
}

func TestRemoteTerminalCacheCutoverGuidance(t *testing.T) {
	raw := []byte(`{"cache_cutover_state":"uncertain","cache_cutover_result":{"state":"uncertain","invalidation_effective":"uncertain","operations":1,"failed_entries":2,"remaining_entries":3,"recovery_guidance":"Configuration is live. Repair storage and reconcile cache scopes."}}`)
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		exit := renderTerminal(remoteCommon{}, "apply", "applied_degraded", false, "", nil, "apply-624", "idempotent-624", "boot", raw)
		if exit != 4 {
			t.Fatalf("degraded committed apply exit=%d", exit)
		}
		if !strings.Contains(out.String(), "cache cutover: uncertain") || !strings.Contains(out.String(), "Configuration is live.") || strings.Contains(out.String(), "not yet serving") {
			t.Fatalf("misleading cache result: %s", out.String())
		}
	})
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		if exit := renderTerminal(remoteCommon{json: true}, "apply", "applied_degraded", false, "", nil, "apply-624", "idempotent-624", "boot", raw); exit != 4 {
			t.Fatal(exit)
		}
		if !strings.Contains(out.String(), "cache_cutover_result") || !strings.Contains(out.String(), "recovery_guidance") {
			t.Fatal(out.String())
		}
	})
}

func TestRemoteStatusShowsCorrelatedCutoverRecovery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/config/applies/apply-624" {
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"api_version":"v1","apply_id":"apply-624","state":"terminal","terminal":true,"outcome":"applied_degraded","ok":true,"degraded":[],"boot_id":"boot","cache_cutover_state":"uncertain","cache_cutover_result":{"state":"uncertain","invalidation_effective":"uncertain","operations":1,"failed_entries":1,"remaining_entries":1,"recovery_guidance":"Configuration is live. Reconcile the cache scopes."}}`)
	}))
	defer srv.Close()
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		if code := cmdRemoteStatus([]string{"--endpoint", srv.URL, "--apply-id", "apply-624"}); code != 0 {
			t.Fatalf("status=%d %s", code, errOut.String())
		}
		if !strings.Contains(out.String(), "cache cutover: uncertain") || !strings.Contains(out.String(), "Reconcile the cache scopes") {
			t.Fatal(out.String())
		}
	})
}
