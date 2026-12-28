// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"jul/internal/adminapi"
	"jul/internal/adminclient"
)

func TestAskJulHandoffChecksPermissionsAndTarget(t *testing.T) {
	finding := adminapi.Diagnosis{Code: adminapi.DiagnosisRouteSelectionObserved,
		Target:    adminapi.DiagnosisTarget{Kind: "serving", ServingVersion: "ev1:test", BootID: "boot", Generation: 1},
		Freshness: adminapi.DiagnosisFreshness{State: "current", GenerationActivatedAt: "2026-01-01T00:00:00Z"}}
	current := adminapi.StatusResponse{ServingVersion: finding.Target.ServingVersion, BootID: finding.Target.BootID}
	generation := finding.Target.Generation
	activated := finding.Freshness.GenerationActivatedAt
	permission := "allowed"
	var statuses int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/status" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		statuses++
		w.Header().Set(adminapi.DiagnosisAskJulHandoffHeader, permission)
		w.Header().Set(adminapi.DiagnosisHandoffGenerationHeader, strconv.FormatUint(generation, 10))
		w.Header().Set(adminapi.DiagnosisHandoffActivatedHeader, activated)
		_ = json.NewEncoder(w).Encode(current)
	}))
	defer ts.Close()
	client, err := adminclient.New(adminclient.Config{Endpoint: ts.URL})
	if err != nil {
		t.Fatal(err)
	}
	finding.Scope.Question = adminapi.DiagnosisQuestionCache
	response := adminclient.RawResponse{AskJulHandoffAuthorized: true}
	missingTarget := finding
	missingTarget.Target.BootID = ""
	if err := checkAskJulHandoff(context.Background(), client, missingTarget, response, false); err == nil {
		t.Fatal("finding without a verifiable target accepted")
	}
	missingActivation := finding
	missingActivation.Freshness.GenerationActivatedAt = ""
	if err := checkAskJulHandoff(context.Background(), client, missingActivation, response, false); err == nil {
		t.Fatal("finding without activation time accepted")
	}
	if err := checkAskJulHandoff(context.Background(), client, finding, response, true); err != nil {
		t.Fatal(err)
	}
	if err := checkAskJulHandoff(context.Background(), client, finding, adminclient.RawResponse{}, true); err == nil || statuses != 1 {
		t.Fatalf("missing permission attestation accepted: %v, status checks %d", err, statuses)
	}
	permission = "route"
	if err := checkAskJulHandoff(context.Background(), client, finding, response, true); err == nil {
		t.Fatal("revoked permission attestation accepted")
	}
	finding.Scope.Question = ""
	if err := checkAskJulHandoff(context.Background(), client, finding, response, true); err != nil {
		t.Fatalf("route handoff with required permissions failed: %v", err)
	}
	permission = "allowed"
	generation++
	if err := checkAskJulHandoff(context.Background(), client, finding, response, true); err == nil {
		t.Fatal("superseded generation accepted")
	}
	generation--
	activated = "2026-01-01T00:00:01Z"
	if err := checkAskJulHandoff(context.Background(), client, finding, response, true); err == nil {
		t.Fatal("changed activation time accepted")
	}
	activated = ""
	if err := checkAskJulHandoff(context.Background(), client, finding, response, true); err == nil {
		t.Fatal("missing status attestation accepted")
	}
	activated = finding.Freshness.GenerationActivatedAt
	current.ServingVersion = "ev1:other"
	if err := checkAskJulHandoff(context.Background(), client, finding, response, true); err == nil {
		t.Fatal("superseded serving version accepted")
	}
	denied := finding
	denied.Code = adminapi.DiagnosisPermissionDenied
	if err := checkAskJulHandoff(context.Background(), client, denied, response, false); err == nil {
		t.Fatal("permission-denied finding accepted")
	}
}

func TestRemoteDiagnosePacingPoolReportsObservedRateReduction(t *testing.T) {
	const time = "2026-01-01T00:00:00Z"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req adminapi.DiagnoseRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		want := adminapi.DiagnoseRequest{Question: "pacing_pool", Pool: "media", PacingDirection: "upload"}
		if req != want {
			t.Errorf("request = %+v, want %+v", req, want)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(adminapi.Diagnosis{
			Schema: adminapi.DiagnosisSchemaV1, Code: adminapi.DiagnosisPacingPoolObserved, Conclusion: adminapi.ConclusionObserved,
			Scope: adminapi.DiagnosisScope{Question: req.Question, Pool: req.Pool, PacingDirection: req.PacingDirection},
			Evidence: []adminapi.DiagnosisEvidence{{Type: "observed", Source: "pacing.runtime", Time: time,
				PacingPool: &adminapi.DiagnosisPacingPool{Direction: "upload", Pool: "media", LendUnusedCapacity: true,
					ReservedRateBytesPerSecond: 60, ShareReductionFreshness: "current", ShareReductionWindowSec: 30,
					SharedRateReductionBytesPerSecond: 60, LastShareReductionAt: time,
				},
			}},
		})
	}))
	defer ts.Close()
	file := filepath.Join(t.TempDir(), "admin.token")
	if err := os.WriteFile(file, []byte("test-diagnose-token-32-chars-00000"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--endpoint", ts.URL, "--token-file", file, "--question", "pacing_pool", "--pool", "media", "--pacing-direction", "upload"}
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		if code := cmdRemoteDiagnose(args); code != 0 {
			t.Fatal(code, errOut.String())
		}
		if !strings.Contains(out.String(), "Observed upload pool media") ||
			!strings.Contains(out.String(), "Shared scheduler rate fell by 60 B/s at "+time) {
			t.Fatalf("missing aggregate output: %s", out)
		}
	})
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		if code := cmdRemoteDiagnose(append(slices.Clone(args), "--ask")); code == 0 ||
			out.Len() != 0 || !strings.Contains(errOut.String(), "does not support --ask") {
			t.Fatalf("pool-only evidence was eligible for Ask: %d %s %s", code, out, errOut)
		}
	})
}

func TestRemoteDiagnoseNativeQuestionsDoNotHandoff(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req adminapi.DiagnoseRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}

		if req.Question != adminapi.DiagnosisQuestionUpstream || (req.Pool != "api" && req.Pool != "fallback") || req.Method != "" {
			t.Errorf("invalid standalone pool request: %+v", req)
		}
		w.Header().Set("Content-Type", "application/json")
		if req.Pool == "fallback" {
			_ = json.NewEncoder(w).Encode(adminapi.Diagnosis{
				Schema: adminapi.DiagnosisSchemaV1, Code: adminapi.DiagnosisRouteUnexpectedSelection, Conclusion: adminapi.ConclusionLikely,
			})
			return
		}
		_ = json.NewEncoder(w).Encode(adminapi.Diagnosis{
			Schema: adminapi.DiagnosisSchemaV1, Code: adminapi.DiagnosisUpstreamNoEligible, Conclusion: adminapi.ConclusionObserved,
			Scope: adminapi.DiagnosisScope{Question: req.Question, Pool: req.Pool},
			Evidence: []adminapi.DiagnosisEvidence{
				{Type: "observed", Source: "upstream.pool", PoolHealth: &adminapi.DiagnosisPoolHealth{Members: 1, ProbeIntervalMs: 1000}},
				{Type: "observed", Source: "upstream.pool", Time: "2026-01-01T00:00:00Z", MemberHealth: &adminapi.DiagnosisMemberHealth{
					Backend: "127.0.0.1:8081", Active: "healthy", Circuit: "available", Eligible: false, AtCapacity: true,
					ProbePassed: new(true), ProbeHTTPStatus: 200, ProbePolicyBound: true,
					ProbeDirectPasses: 2, ProbeDirectPassSince: "2026-01-01T00:00:00Z",
				}},
			},
		})
	}))
	defer ts.Close()
	file := filepath.Join(t.TempDir(), "admin.token")
	if err := os.WriteFile(file, []byte("test-diagnose-token-32-chars-00000"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := []string{"--endpoint", ts.URL, "--token-file", file}
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		if code := cmdRemoteDiagnose(append(slices.Clone(base), "--question", "upstream", "--pool", "api")); code != 0 {
			t.Fatal(code, errOut.String())
		}
		if !strings.Contains(out.String(), "1 serving members") || !strings.Contains(out.String(), "(at capacity); last probe passed true") ||
			!strings.Contains(out.String(), "HTTP status 200") ||
			!strings.Contains(out.String(), "current HTTP probe policy matched; direct passes 2 since 2026-01-01T00:00:00Z") {
			t.Fatalf("missing operator pool/member evidence: %s", out)
		}
	})
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		if code := cmdRemoteDiagnose(append(slices.Clone(base), "--question", "upstream", "--pool", "fallback")); code == 0 ||
			out.Len() != 0 || !strings.Contains(errOut.String(), "answered a different diagnosis question") {
			t.Fatalf("route fallback was not rejected: %d %s %s", code, out, errOut)
		}
	})
	for _, args := range [][]string{
		{"--question", "upstream"},
		{"--question", "admission"},
		{"--question", "discovery"},
		{"--question", "discovery", "--pool", "api", "--ask"},
		{"--question", "http3", "--listen", "127.0.0.1:8443", "--tls-check"},
		{"--question", "http3", "--ask"},
		{"--question", "pressure", "--ask"},
		{"--question", "upstream", "--pool", "api", "--ask"},
		{"--question", "traffic", "--host", "test", "--path", "/"},
		{"--question", "waf", "--trace-id", "test", "--request-id", "test"},
		{"--question", "waf", "--event-id", "wev_0123456789abcdef0123456789abcdef", "--ask"},
	} {
		withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
			if code := cmdRemoteDiagnose(append(slices.Clone(base), args...)); code == 0 {
				t.Fatalf("invalid arguments %v succeeded: %s %s", args, out, errOut)
			}
		})
	}
}

func TestRenderHTTP3FindingSeparatesInventoryAndServingEvidence(t *testing.T) {
	var out bytes.Buffer
	const addr = "127.0.0.1:8443"
	v := &adminapi.DiagnosisHTTP3{
		Compiled: true, ActivationID: 3, Listeners: []string{addr}, MoreListeners: true,
	}
	renderHTTP3Finding(&out, v)
	if !strings.Contains(out.String(), "Bound listeners: "+addr) ||
		!strings.Contains(out.String(), "Use --listen to inspect a known address") {
		t.Fatalf("truncated inventory has no actionable next step: %s", &out)
	}
	out.Reset()
	v.Listener = &adminapi.DiagnosisHTTP3Listener{
		Listen: addr, TLS: true, QUICState: "degraded", AltSvc: "clear",
		Failure: "accept_loop_failed", CertificateVerdict: adminapi.DiagnosisTLSNameMismatch,
		Observations: []adminapi.DiagnosisHTTP3ProtocolObservation{
			{Protocol: "h3", State: "superseded", ActivationID: 2, ConnectionActivation: 2},
		},
	}
	renderHTTP3Finding(&out, v)
	for _, want := range []string{
		"QUIC degraded; Alt-Svc clear", "Local QUIC failure: accept_loop_failed",
		"Installed certificate verdict: " + adminapi.DiagnosisTLSNameMismatch,
		"activation 2 (superseded); QUIC connection activation 2",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q from listener evidence: %s", want, &out)
		}
	}
}

func TestRenderDiscoveryFindingDoesNotPresentPartialEligibilityAsZero(t *testing.T) {
	var out bytes.Buffer
	renderDiscoveryFinding(&out, adminapi.Diagnosis{
		Scope: adminapi.DiagnosisScope{Pool: "api", PoolScheme: "https"},
		Discovery: &adminapi.DiagnosisDiscovery{
			Source: "upstream.discovery_worker", Provider: "dns_srv", Worker: 3, LatestOutcome: "failed",
			Membership: &adminapi.DiagnosisDiscoveryMembers{
				Total: 17, Source: "worker", Truncated: true, Retained: true,
			},
		},
	})
	for _, want := range []string{
		"Serving pool: api (https)", "last result failed", "Members: 17 (worker); retained: true",
		"Full eligibility unavailable (sample truncated)",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("want %q in discovery finding:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "Eligible: 0") {
		t.Fatalf("truncated membership reported as zero:\n%s", out.String())
	}
}

func TestRenderDiscoveryFindingSeparatesRecoveryProbeEligibility(t *testing.T) {
	var out bytes.Buffer
	renderDiscoveryFinding(&out, adminapi.Diagnosis{
		Scope: adminapi.DiagnosisScope{Pool: "api", PoolScheme: "https"},
		Discovery: &adminapi.DiagnosisDiscovery{Membership: &adminapi.DiagnosisDiscoveryMembers{
			Total: 1, Eligible: new(1), OrdinaryEligible: new(0), ProbeEligible: new(1),
		}},
	})
	if !strings.Contains(out.String(), "Eligible: 0 ordinary, 1 recovery probe") {
		t.Fatalf("rendered a recovery probe as ordinary eligibility:\n%s", out.String())
	}
}

func TestRenderDiagnosisDistinguishesPressureAndConnectionAdmission(t *testing.T) {
	process := adminapi.Diagnosis{
		Pressure: &adminapi.DiagnosisPressure{
			Process: &adminapi.DiagnosisProcessCapacity{
				DescriptorKind: "handles", OpenDescriptors: new(uint64(0)), DescriptorLimitSource: "unavailable", DescriptorState: "limit_unavailable",
			},
			Inspection: &adminapi.DiagnosisInspectionPressure{
				Mode: "observe", LimitsVersion: 3, MaxBytes: 256, UsedBytes: 128,
				Decisions: []adminapi.DiagnosisInspectionDecision{{Reason: "byte_saturated", WouldRefuse: 2}},
			},
		},
	}
	var out bytes.Buffer
	renderDiagnosis(&out, process)
	for _, want := range []string{
		"RSS unavailable bytes; no RSS denominator",
		"handles: open 0, limit unavailable (unavailable), headroom unavailable",
		"128/256 accounted bytes",
		"byte_saturated since boot: 0 refused, 2 would refuse",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("want %q in process finding:\n%s", want, out.String())
		}
	}
	out.Reset()
	process.Pressure = &adminapi.DiagnosisPressure{}
	renderDiagnosis(&out, process)
	if !strings.Contains(out.String(), "Process capacity unavailable") || !strings.Contains(out.String(), "Inspection evidence unavailable") {
		t.Fatalf("missing sources presented as zero: %s", out.String())
	}
	out.Reset()
	renderDiagnosis(&out, adminapi.Diagnosis{
		Scope: adminapi.DiagnosisScope{Listen: "127.0.0.1:8080"},
		Admission: &adminapi.DiagnosisAdmission{ActivationID: 2, Transports: []adminapi.DiagnosisTransportGate{
			{Transport: "tcp", Source: "listener.tcp_cap", State: "capped", Queue: &adminapi.DiagnosisConnectionQueue{
				Active: 1, Waiting: 1, Limit: 1, Queued: 0,
			}},
			{Transport: "quic", Source: "listener.quic_cap", State: "capability_unavailable"},
		}},
	})
	for _, want := range []string{"127.0.0.1:8080 (activation 2)", "1 active, 1 waiting, cap 1", "0 queued since", "(not refusals)", "quic (listener.quic_cap): capability_unavailable"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("want %q in transport finding:\n%s", want, out.String())
		}
	}
}

func TestRenderDiagnosisTriageSeparatesWindowFromCurrentPool(t *testing.T) {
	var out bytes.Buffer
	renderDiagnosis(&out, adminapi.Diagnosis{
		Scope: adminapi.DiagnosisScope{Question: "triage"},
		Triage: &adminapi.DiagnosisTriage{
			Scope: adminapi.DiagnosisTriageScope{Kind: "pool", Name: "origin", Scheme: "https"},
			Owner: "observability.http", State: "sampled", Fallback: "route_labels_disabled",
			Window: &adminapi.DiagnosisTriageWindow{
				Start: "2026-01-01T00:00:00Z", End: "2026-01-01T00:00:10Z",
				Impact: adminapi.DiagnosisTriageImpact{
					Requests: 5, Affected: 2, HTTP5xx: 2,
					Failures:              []adminapi.DiagnosisTriageFailure{{Class: "upstream_timeout", Requests: 1}},
					LastClassifiedFailure: "upstream_timeout", LastFailureAt: "2026-01-01T00:00:07Z",
				},
				RankingState: "partial",
				Buckets: []adminapi.DiagnosisTriageRank{{
					Scope:  adminapi.DiagnosisTriageScope{Kind: "bucket", Name: "_unidentified"},
					Impact: adminapi.DiagnosisTriageImpact{Requests: 1, Affected: 1, HTTP5xx: 1},
				}},
			},
			Pool: &adminapi.DiagnosisTriagePool{
				Name: "origin", Scheme: "https", Owner: "upstream.pool", State: "membership_incomplete",
				Members: 40, Active: 3, Pending: 1, MaxPending: 4,
			},
		},
	})
	for _, want := range []string{
		"pool origin https", "Scope fallback: route_labels_disabled",
		"Sampled window: 2026-01-01T00:00:00Z to 2026-01-01T00:00:10Z",
		"5 completed, 2 affected, 2 HTTP 5xx", "upstream_timeout: 1", "Last classified failure: upstream_timeout",
		"upstream.pool, membership_incomplete", "unknown eligible of 40", "active 3 (unlimited), pending 1 (limit 4)",
		"Ranking: partial", "bucket _unidentified: 1 completed, 1 affected, 1 HTTP 5xx",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q from:\n%s", want, out.String())
		}
	}
}

func TestRemoteDiagnoseGRPCHumanEvidence(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req adminapi.DiagnoseRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.Question != adminapi.DiagnosisQuestionGRPC || req.RequestID != "grpc-request" {
			t.Errorf("unexpected request: %+v", req)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(adminapi.Diagnosis{
			Schema: adminapi.DiagnosisSchemaV1, Code: "grpc.application_status", Conclusion: adminapi.ConclusionObserved,
			Scope: adminapi.DiagnosisScope{Question: req.Question, Method: req.Method, Host: req.Host,
				Path: req.Path, RequestID: req.RequestID},
			Evidence: []adminapi.DiagnosisEvidence{
				{Type: "observed", Source: "access_log.tail", Method: "POST", Path: "/v1/echo", Status: 200, Generation: 3},
				{Type: "observed", Source: "access_log.tail", Fact: "grpc_outcome", RouteID: "echo-route",
					GRPC: &adminapi.DiagnosisGRPCOutcome{Mode: "transcoded", Outcome: "application_status",
						RPC: "echo.EchoService.Echo", Backend: "echo-backend", Status: "InvalidArgument"}},
			},
		})
	}))
	defer ts.Close()
	token := filepath.Join(t.TempDir(), "admin.token")
	if err := os.WriteFile(token, []byte("test-diagnose-token-32-chars-00000"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--endpoint", ts.URL, "--token-file", token, "--question", "grpc", "--host", "test", "--path", "/v1/echo", "--method", "POST"}
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		if code := cmdRemoteDiagnose(slices.Clone(args)); code == 0 || !strings.Contains(errOut.String(), "--request-id is required") {
			t.Fatalf("missing gRPC reference was not rejected: %d %s %s", code, out, errOut)
		}
	})
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		if code := cmdRemoteDiagnose(append(args, "--request-id", "grpc-request")); code != 0 {
			t.Fatal(code, errOut.String())
		}
		text := out.String()
		if !strings.Contains(text, "echo.EchoService.Echo") || !strings.Contains(text, "status InvalidArgument") ||
			!strings.Contains(text, "generation 3") || strings.Contains(text, "attempt count unavailable") {
			t.Fatalf("incorrect gRPC attribution: %s", text)
		}
	})
}

func TestRemoteDiagnoseNativeTCPDistinguishesAdmissionFromDial(t *testing.T) {
	scope := adminapi.DiagnosisStreamScope{Transport: "tcp", Listen: "127.0.0.1:16000", RouteID: "route", Pool: "edge:read"}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req adminapi.DiagnoseRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.Question != "stream" || req.Transport != "tcp" || req.Pool != scope.Pool || req.Listen != scope.Listen ||
			req.RequestID != "" || req.StreamRef != "" {
			t.Errorf("invalid native TCP scope: %+v", req)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(adminapi.Diagnosis{
			Schema: adminapi.DiagnosisSchemaV1, Code: "stream.observed", Conclusion: adminapi.ConclusionObserved,
			Scope: adminapi.DiagnosisScope{Question: req.Question},
			LongLived: &adminapi.DiagnosisLongLived{
				Owner: "l4_stream_server", State: "observed", Activation: 2, WindowSeconds: 60, ActiveCapacity: 256, RecentCapacity: 256,
				Installed: []adminapi.DiagnosisStreamScope{scope},
				Population: []adminapi.DiagnosisStreamPopulation{
					{Scope: scope, Transport: "tcp", Activation: 2, Freshness: "current", Phase: "terminal", Stage: "upstream_admission",
						Outcome: "admission_refused", Count: 1},
					{Scope: scope, Transport: "tcp", Activation: 2, Freshness: "current", Phase: "terminal", Stage: "backend_dial",
						Outcome: "backend_dial_failed", Reason: "connection_refused", Dispatched: true, Count: 1, DialAttempts: 1, DialFailures: 1},
					{Scope: scope, Transport: "tcp", Activation: 1, Freshness: "superseded", Phase: "active", Stage: "backend_dial",
						Dispatched: true, Count: 1, DialAttempts: 2, DialFailures: 1, LastDialFailure: "connection_refused", DecisionProvenance: "unknown"},
				},
			},
		})
	}))
	defer ts.Close()
	token := filepath.Join(t.TempDir(), "admin.token")
	if err := os.WriteFile(token, []byte("test-diagnose-token-32-chars-00000"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--endpoint", ts.URL, "--token-file", token, "--question", "stream", "--transport", "tcp", "--listen", scope.Listen, "--pool", scope.Pool}
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		if code := cmdRemoteDiagnose(args); code != 0 {
			t.Fatal(code, errOut.String())
		}
		text := out.String()
		if !strings.Contains(text, "admission_refused; dispatch=false") ||
			!strings.Contains(text, "backend_dial_failed; connection_refused; dispatch=true") ||
			!strings.Contains(text, "dial attempts=1 failures=1") ||
			!strings.Contains(text, "dial attempts=2 failures=1; last dial failure=connection_refused; pool decision provenance=unknown") {
			t.Fatalf("TCP admission and attempted dial did not remain distinct: %s", text)
		}
	})
}

func TestRemoteDiagnoseCLI(t *testing.T) {
	var got adminapi.DiagnoseRequest
	var rawKeys map[string]json.RawMessage
	var reply any
	status := 200
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/diagnose" {
			t.Errorf("wrong operation %s %s", r.Method, r.URL.Path)
		}
		got = adminapi.DiagnoseRequest{}
		raw, _ := io.ReadAll(r.Body)
		rawKeys = map[string]json.RawMessage{}
		if err := json.Unmarshal(raw, &rawKeys); err != nil {
			t.Error(err)
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(reply)
	}))
	defer ts.Close()
	file := filepath.Join(t.TempDir(), "admin.token")
	if err := os.WriteFile(file, []byte("test-diagnose-token-32-chars-00000"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := []string{"--endpoint", ts.URL, "--token-file", file}

	observed := adminapi.Diagnosis{
		Schema: adminapi.DiagnosisSchemaV1, Code: adminapi.DiagnosisTargetUnattributed, Conclusion: adminapi.ConclusionUnknown,
		Summary:     "Jul answered 502; the access log names no upstream.",
		Simulation:  adminapi.DiagnosisSimulation{Intent: "differs"},
		Attribution: "unattributed",
		Target:      adminapi.DiagnosisTarget{Kind: "serving", ServingVersion: "sv1", BootID: "boot1"},
		Evidence: []adminapi.DiagnosisEvidence{
			{Type: "simulated", Source: "router.explain", Against: "serving", Selected: &adminapi.DiagnosisSelection{Listen: "127.0.0.1:18081", MatchType: "exact", Match: "/api/", Action: "proxy", Target: "http://127.0.0.1:18082"}},
			{Type: "simulated", Source: "router.explain", Against: "serving", Selected: &adminapi.DiagnosisSelection{Listen: "l", MatchType: "prefix", Match: "/", Action: "proxy", Upstream: "pool"}},
			{Type: "simulated", Source: "router.explain", Against: "serving", Detail: "no listener accepts the host"},
			{Type: "observed", Source: "access_log.tail", Method: "GET", Host: "h", Path: "/api/", Status: 502, UpstreamReason: "connect_refused", Time: "2026-01-01T00:00:00Z"},
			{Type: "unavailable", Source: "access_log.tail", Detail: "access logging is disabled"},
		},
		Limitations: []string{"The access-log tail records no upstream identity."},
		Freshness:   adminapi.DiagnosisFreshness{State: "current", GenerationActivatedAt: "2026-01-01T00:00:00Z"},
		Provenance:  adminapi.DiagnosisProvenance{Producer: "jul", EvidenceReads: 2, RecordsRead: 3, BytesRead: 900, Provider: "not_used"},
		NextCheck: adminapi.DiagnosisNextCheck{
			Confirm: "Check the upstream log.", Request: "curl -H 'X-Request-ID: diag-1' http://h/api/",
			Jul:  []adminapi.DiagnosisNativeCheck{{CLI: "jul status --json", API: "GET /api/v1/status", Permission: "status:read", Purpose: "serving version"}, {API: "GET /api/observability/logs", Permission: "observability:read", Purpose: "tail"}},
			Docs: "docs/ask-jul.md#diagnose-a-request",
		},
	}
	reply = observed
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		args := append(append([]string{}, base...), "--host", "127.0.0.1:18081", "--path", "/api/", "--request-id", "diag-1",
			"--scheme", "https", "--intended-target", "http://127.0.0.1:18083", "--sent-under-version", "sv1", "--sent-under-boot", "boot1", "--target-version", "sv1")
		if code := cmdRemoteDiagnose(args); code != 0 {
			t.Fatal(code, errOut.String())
		}
		// The route question is the server default; naming it would make a
		// server that predates the field reject ordinary diagnosis.
		if _, sent := rawKeys["question"]; sent {
			t.Fatalf("question sent without --question: %+v", got)
		}
		if got.Method != "GET" || got.Scheme != "https" || got.RequestID != "diag-1" || got.SentUnder == nil || got.SentUnder.BootID != "boot1" || got.Target == nil || got.Target.ServingVersion != "sv1" || got.Target.BootID != "" {
			t.Fatalf("request = %+v", got)
		}
		text := out.String()
		for _, want := range []string{
			"Diagnosis: evidence.target_unattributed (conclusion: unknown)",
			"exact /api/ on 127.0.0.1:18081 -> proxy http://127.0.0.1:18082 (intended target: differs)",
			"-> proxy upstream pool",
			"no route: no listener accepts the host",
			"status 502 upstream_reason connect_refused at 2026-01-01T00:00:00Z",
			"Unavailable (access_log.tail):  access logging is disabled",
			"Upstream attribution:  unattributed",
			"  - The access-log tail records no upstream identity.",
			"Request (Jul sends nothing):  curl",
			"jul status --json  (GET /api/v1/status)  [status:read]",
			"GET /api/observability/logs  [observability:read]",
			"Docs:  docs/ask-jul.md#diagnose-a-request",
			"provider not_used",
		} {
			if !strings.Contains(text, want) {
				t.Fatalf("missing %q in:\n%s", want, text)
			}
		}
	})
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		if code := cmdRemoteDiagnose(append(append([]string{}, base...), "--host", "h", "--path", "/", "--question", "cache", "--json")); code != 0 {
			t.Fatal(code, errOut.String())
		}
		if got.Question != "cache" || got.SentUnder != nil || got.Target != nil {
			t.Fatalf("empty targets sent: %+v", got)
		}
		if _, sent := rawKeys["scheme"]; sent {
			t.Fatalf("default scheme sent to a possibly older server: %+v", got)
		}
		var v struct {
			Command   string             `json:"command"`
			OK        bool               `json:"ok"`
			Diagnosis adminapi.Diagnosis `json:"diagnosis"`
		}
		if err := json.Unmarshal(out.Bytes(), &v); err != nil || !v.OK || v.Command != "diagnose" || v.Diagnosis.Code != observed.Code || len(v.Diagnosis.Evidence) != 5 {
			t.Fatal(err, out.String())
		}
	})
	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		args := append(append([]string{}, base...), "--host", "h", "--path", "/", "--ask")
		if code := cmdRemoteDiagnose(args); code != 1 ||
			!strings.Contains(out.String(), "Diagnosis: evidence.target_unattributed") ||
			!strings.Contains(errOut.String(), "explicit ask:use") {
			t.Fatalf("permission-denied handoff: exit=%d, stdout=%s, stderr=%s", code, out.String(), errOut.String())
		}
	})
	for _, args := range [][]string{
		{"--host", "h"}, {"--path", "/"}, {"--host", "h", "--path", "/", "extra"},
		{"--host", "h", "--path", "/", "--ask-settings", "settings.toml"},
		{"--host", "h", "--path", "/", "--ask", "--json"},
	} {
		withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
			if code := cmdRemoteDiagnose(append(append([]string{}, base...), args...)); code != 2 {
				t.Fatalf("args %v exit %d", args, code)
			}
		})
	}
	status = http.StatusTooManyRequests
	reply = map[string]any{"error": map[string]any{"code": "rate_limited", "message": "a diagnosis is already running for this principal"}}
	for _, jsonMode := range []bool{false, true} {
		withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
			args := append(append([]string{}, base...), "--host", "h", "--path", "/")
			if jsonMode {
				args = append(args, "--json")
			}
			if code := cmdRemoteDiagnose(args); code == 0 || !strings.Contains(out.String()+errOut.String(), "already running") {
				t.Fatal(code, out.String(), errOut.String())
			}
		})
	}
}

func TestRenderDiagnosisRouteRatePolicy(t *testing.T) {
	var out bytes.Buffer
	renderDiagnosis(&out, adminapi.Diagnosis{Evidence: []adminapi.DiagnosisEvidence{{
		Status: 200, Traffic: &adminapi.DiagnosisTrafficDecision{
			Control: "rate_limit", Phase: "request", Decision: "allowed", Category: "rate", RoutePolicyBound: true,
		},
	}}})
	if !strings.Contains(out.String(), "rate_limit: allowed") ||
		!strings.Contains(out.String(), "Current route rate policy matched the recorded local decision.") {
		t.Fatalf("missing route rate policy evidence: %s", out.String())
	}
}

func TestRenderDiagnosisAttemptHistory(t *testing.T) {
	var out bytes.Buffer
	renderDiagnosis(&out, adminapi.Diagnosis{
		Code: adminapi.DiagnosisRouteSelectionObserved, Conclusion: adminapi.ConclusionObserved, Attribution: adminapi.AttributionObserved,
		Target: adminapi.DiagnosisTarget{ServingVersion: "sv1", BootID: "b1", Generation: 3},
		Evidence: []adminapi.DiagnosisEvidence{
			{Type: "observed", Source: "access_log.tail", Fact: "outcome", Method: "GET", Host: "h", Path: "/api/", Status: 200, Generation: 3, AttemptsTotal: 5, AttemptsTruncated: true},
			{Type: "observed", Source: "access_log.tail", Fact: "attempt", Attempt: &adminapi.DiagnosisAttempt{N: 1, Backend: "10.0.0.1:80", Outcome: "upstream_connect_failed"}},
			{Type: "observed", Source: "access_log.tail", Fact: "attempt", Attempt: &adminapi.DiagnosisAttempt{N: 2, Backend: "10.0.0.2:80", Outcome: adminapi.AttemptOutcomeResponse, Status: 200}},
			{Type: "observed", Source: "access_log.tail", Fact: "responder", Responder: "10.0.0.2:80"},
		},
	})
	for _, want := range []string{
		"status 200 in generation 3; 5 upstream attempt(s) (truncated)",
		"  Attempt 1:  10.0.0.1:80 upstream_connect_failed (no response)",
		"  Attempt 2:  10.0.0.2:80 response 200",
		"  Responded:  10.0.0.2:80",
		"Upstream attribution:  observed",
		"boot_id b1, generation 3 (freshness: ",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
}

func TestRenderDiagnosisBackendTLSFailure(t *testing.T) {
	var out bytes.Buffer
	renderDiagnosis(&out, adminapi.Diagnosis{Evidence: []adminapi.DiagnosisEvidence{{
		Type: "observed", Source: "access_log.tail", Fact: "attempt",
		Attempt: &adminapi.DiagnosisAttempt{N: 1, Backend: "127.0.0.1:8443", Outcome: "upstream_tls_identity", TLSFailure: "unknown_authority"},
	}}})
	text := out.String()
	if !strings.Contains(text, "Attempt 1:  127.0.0.1:8443 upstream_tls_identity; backend TLS: unknown_authority (no response)") ||
		strings.Contains(text, "Responded:") {
		t.Fatalf("want a TLS failure without a responder; got:\n%s", text)
	}
}

func TestRenderLifecycleDistinguishesCacheResponseFromOriginAttempt(t *testing.T) {
	lifecycle := adminapi.DiagnosisLifecycle{
		RouteID: "catalog", LastStage: "cache", WAFState: "not_observed", CacheState: "observed",
		TerminalState: "response_status_recorded", Status: 200, DispatchState: "observed", AttemptsTotal: 1,
		Attempts: []adminapi.DiagnosisAttempt{{N: 1, Backend: "origin:80", Outcome: adminapi.AttemptOutcomeResponse, Status: 503}},
	}
	d := adminapi.Diagnosis{Lifecycle: &lifecycle}
	var out bytes.Buffer
	renderDiagnosis(&out, d)
	text := out.String()
	for _, want := range []string{
		"route catalog; last observed cache; dispatch observed",
		"Terminal: response_status_recorded (200)",
		"Attempt 1: origin:80 response",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q from lifecycle: %s", want, text)
		}
	}
	if strings.Contains(text, "Responder:") {
		t.Fatalf("cache response was attributed to the attempted origin: %s", text)
	}
	lifecycle.LastStage = "upstream"
	lifecycle.Responder = "origin:80"
	lifecycle.Status = 503
	out.Reset()
	renderDiagnosis(&out, d)
	if !strings.Contains(out.String(), "Responder: origin:80") {
		t.Fatalf("missing explicitly relayed response: %s", out.String())
	}
}

func TestRenderDiagnosisMissingAttemptCountAsUnavailable(t *testing.T) {
	var out bytes.Buffer
	renderDiagnosis(&out, adminapi.Diagnosis{
		Evidence: []adminapi.DiagnosisEvidence{
			{Type: "observed", Source: "access_log.tail", Fact: "outcome", Method: "GET", Host: "h", Path: "/", Status: 200, Generation: 3},
		},
	})
	if !strings.Contains(out.String(), "in generation 3; upstream attempt count unavailable") {
		t.Fatalf("missing unavailable attempt count in:\n%s", out.String())
	}
	if strings.Contains(out.String(), "0 upstream attempt(s)") {
		t.Fatalf("rendered missing attempt count as zero:\n%s", out.String())
	}
}

func TestRenderDiagnosisExplicitNoAttempt(t *testing.T) {
	for _, reason := range []string{"admission_rejected", "no_eligible_backend"} {
		t.Run(reason, func(t *testing.T) {
			var out bytes.Buffer
			renderDiagnosis(&out, adminapi.Diagnosis{Evidence: []adminapi.DiagnosisEvidence{{
				Type: "observed", Source: "access_log.tail", Fact: "outcome",
				Generation: 3, UpstreamNotAttempted: reason,
			}}})
			if !strings.Contains(out.String(), "0 upstream attempts ("+reason+")") ||
				strings.Contains(out.String(), "upstream attempt count unavailable") {
				t.Fatalf("no-attempt evidence rendered incorrectly:\n%s", out.String())
			}
		})
	}
}

func TestRenderDiagnosisCacheQuestion(t *testing.T) {
	var out bytes.Buffer
	renderDiagnosis(&out, adminapi.Diagnosis{
		Code: adminapi.DiagnosisCacheBypassObserved, Conclusion: adminapi.ConclusionLikely,
		Scope:      adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionCache},
		Simulation: adminapi.DiagnosisSimulation{Intent: "unknown"},
		Evidence: []adminapi.DiagnosisEvidence{
			{Type: "simulated", Source: "router.explain", Against: "serving", Selected: &adminapi.DiagnosisSelection{Listen: "l", MatchType: "prefix", Match: "/api/", Action: "proxy", Target: "http://u"}},
			{Type: "simulated", Source: "cache.policy", Against: "serving", CachePolicy: &adminapi.DiagnosisCachePolicy{Enabled: true, Route: true, ActionCacheable: true, MethodCacheable: true, CookieBypass: true}},
			{Type: "simulated", Source: "cache.policy", Against: "serving", CachePolicy: &adminapi.DiagnosisCachePolicy{DecisionSamples: true}},
			{Type: "observed", Source: "cache.decisions", Fact: "decision", Host: "h", Path: "/api/", Time: "2026-01-01T00:00:00Z", Decision: &adminapi.DiagnosisCacheDecision{Reason: "cookie_bypass", Stage: "bypass", HasQuery: true}},
			{Type: "observed", Source: "cache.decisions", Fact: "decision", Host: "h", Path: "/api/", Decision: &adminapi.DiagnosisCacheDecision{Reason: "stale_reuse", Stage: "reuse", ForRequest: true}},
			{Type: "observed", Source: "cache.decisions", Fact: "decision", Host: "h", Path: "/api/", Decision: &adminapi.DiagnosisCacheDecision{Reason: "response_stored", Stage: "publication", ForRequest: true, Background: true}},
			{Type: "observed", Source: "cache.decisions", Fact: "decision", Host: "h", Path: "/api/", Decision: &adminapi.DiagnosisCacheDecision{Reason: "response_stored", Stage: "publication", Background: true}},
		},
	})
	text := out.String()
	for _, want := range []string{
		"Simulated (serving):  prefix /api/ on l -> proxy http://u\n",
		"Simulated (serving):  cache policy: cache enabled, location cache on, action cacheable, method cacheable, cookie bypass configured, decision samples off",
		"cache policy: cache disabled, location cache off, action not cacheable, method not cacheable, no cookie bypass, decision samples on",
		"Observed (cache.decisions):  h /api/ decision cookie_bypass (bypass stage) with a query at 2026-01-01T00:00:00Z\n",
		"decision stale_reuse (reuse stage), made for this request\n",
		"decision response_stored (publication stage), made by a background refresh this request triggered\n",
		"decision response_stored (publication stage), made by a background refresh\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Upstream attribution") || strings.Contains(text, "intended target") {
		t.Fatalf("cache finding shows upstream attribution or an intended target:\n%s", text)
	}
}

func TestRemoteDiagnoseReloadUsesExactApplyID(t *testing.T) {
	const applyID = "rl_abcdef123456_4"
	calls := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/diagnose" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		var req adminapi.DiagnoseRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.Question != adminapi.DiagnosisQuestionReload || req.ApplyID != applyID ||
			req.Method != "" || req.Host != "" || req.Path != "" || req.SentUnder != nil ||
			req.Target == nil || req.Target.ServingVersion != "ev1:current" {
			t.Errorf("invalid reload diagnosis request: %+v", req)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(adminapi.Diagnosis{
			Schema:      adminapi.DiagnosisSchemaV1,
			Code:        adminapi.DiagnosisReloadOutcomeObserved,
			Conclusion:  adminapi.ConclusionObserved,
			Summary:     "The exact receipt matches current serving status.",
			Scope:       adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionReload, ApplyID: applyID},
			Simulation:  adminapi.DiagnosisSimulation{Intent: "unknown"},
			Attribution: "not_applicable",
			Target:      adminapi.DiagnosisTarget{Kind: "serving", ServingVersion: "ev1:current", BootID: "abcdef123456"},
			Evidence:    []adminapi.DiagnosisEvidence{{Type: "observed", Source: "managed_apply.ledger", Fact: "apply_receipt", Detail: "Exact receipt read."}},
			Freshness:   adminapi.DiagnosisFreshness{State: "current", ObservedAt: "2026-01-01T00:00:00Z"},
			Provenance:  adminapi.DiagnosisProvenance{Provider: "not_used"},
			NextCheck:   adminapi.DiagnosisNextCheck{Confirm: "Compare exact receipt and current status."},
			Reload: &adminapi.DiagnosisReload{
				ApplyID: applyID, ReceiptAvailable: true, State: "terminal", Outcome: adminapi.OutcomeAppliedLive,
				Terminal: true, Persisted: true, Published: true, ServingVersion: "ev1:current",
				ServingRelation: "current", Deadline: "2026-01-01T00:00:10Z",
				HTTP: &adminapi.DiagnosisReloadPhase{Status: "ok", DurationMS: 5},
			},
		})
	}))
	defer ts.Close()

	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		code := cmdRemoteDiagnose([]string{
			"--endpoint", ts.URL, "--question", "reload", "--apply-id", applyID,
			"--target-version", "ev1:current", "--target-boot", "abcdef123456",
		})
		if code != 0 {
			t.Fatalf("diagnose exit code %d, stderr: %s", code, errOut.String())
		}
		for _, want := range []string{
			applyID, "current relation: current", "managed_apply.ledger",
			"Deadline:  2026-01-01T00:00:10Z", "http: ok (5 ms)",
		} {
			if !strings.Contains(out.String(), want) {
				t.Fatalf("missing %q in reload diagnosis:\n%s", want, out.String())
			}
		}
	})
	if calls != 1 {
		t.Fatalf("diagnosis requests = %d, want 1", calls)
	}
}

func TestRemoteDiagnoseReloadRejectsCrossQuestionArguments(t *testing.T) {
	const applyID = "rl_abcdef123456_4"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid flags reached the server: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer ts.Close()

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"missing apply ID", []string{"--question", "reload"}, "--apply-id is required"},
		{"explicit default method", []string{"--question", "reload", "--apply-id", applyID, "--method", "GET"}, "accepts only --apply-id and an optional target"},
		{"request ID", []string{"--question", "reload", "--apply-id", applyID, "--request-id", "preceding-request"}, "accepts only --apply-id and an optional target"},
		{"apply ID on route question", []string{"--question", "route", "--apply-id", applyID, "--host", "example.test", "--path", "/"}, "--apply-id applies to the reload or change question"},
		{"change needs a route ID", []string{"--question", "change", "--host", "example.test", "--path", "/"}, "--route-id is required for the change question"},
		{"change references on another question", []string{"--question", "route", "--prior-activation", "3"}, "recovery references apply to the change question only"},
		{"arbitrary change window", []string{"--question", "change", "--route-id", "api", "--window-seconds", "30"}, "--window-seconds applies to triage only"},
		{"missing WAF verification input", []string{"--question", "waf_verify"}, "requires --waf-verification-file"},
		{"WAF verification input on another question", []string{"--question", "route", "--host", "example.test", "--path", "/", "--waf-verification-file", "unused"}, "requires --waf-verification-file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
				code := cmdRemoteDiagnose(append([]string{"--endpoint", ts.URL}, tc.args...))
				if code != 2 || out.Len() != 0 || !strings.Contains(errOut.String(), tc.want) {
					t.Fatalf("exit %d, stdout %q, stderr %q; want usage error containing %q", code, out, errOut, tc.want)
				}
			})
		})
	}
}

func TestRemoteDiagnoseChangeShowsExactRecoveryOwners(t *testing.T) {
	const source, completed = "0000000000000001", "2026-01-01T00:00:03Z"
	want := adminapi.DiagnosisChangeReferences{
		RecoveryApplyID: "rollback", RestoredSourceVersion: source, ControlRouteID: "control",
		RouteRequestID: "after", ControlRequestID: "healthy", PriorRequestID: "before",
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req adminapi.DiagnoseRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if r.URL.Path != "/api/v1/diagnose" || req.Question != adminapi.DiagnosisQuestionChange ||
			req.ApplyID != "original" || req.RouteID != "api" || req.Change == nil || *req.Change != want {
			t.Errorf("invalid change diagnosis request: %+v", req)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(adminapi.Diagnosis{
			Schema: adminapi.DiagnosisSchemaV1, Code: "change.recovery_verified", Conclusion: adminapi.ConclusionObserved,
			Scope: adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionChange, RouteID: "api"},
			Change: &adminapi.DiagnosisChange{
				State: "recovery_verified", Authority: "managed", ActivationID: 4,
				Original: &adminapi.DiagnosisReload{ApplyID: "original", Outcome: adminapi.OutcomeAppliedLive, ServingRelation: "historical", PublicationActivation: 3},
				Recovery: &adminapi.DiagnosisReload{ApplyID: "rollback", Outcome: adminapi.OutcomeAppliedLive, ServingRelation: "current", PublicationActivation: 4},
				Disk:     &adminapi.DiagnosisDisk{SourceVersion: source, ServingBaseVersion: source, Relation: "route_equivalent"},
				History:  &adminapi.DiagnosisHistory{SnapshotID: "snapshot", ApplyID: "original"},
				Route:    &adminapi.DiagnosisTriage{State: "sampled"},
				RouteCheck: &adminapi.DiagnosisChangeCheck{
					RouteID: "api", RequestID: "after", Status: 200, Generation: 6, CompletedAt: completed, ResponseSource: "upstream",
				},
				PriorCheck: &adminapi.DiagnosisChangeCheck{RouteID: "api", RequestID: "before", Status: 502, Generation: 5, Time: "2026-01-01T00:00:02Z"},
			},
		})
	}))
	defer ts.Close()

	withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
		code := cmdRemoteDiagnose([]string{
			"--endpoint", ts.URL, "--question", "change", "--host", "example.test", "--path", "/api", "--route-id", "api",
			"--apply-id", "original", "--recovery-apply-id", "rollback", "--restored-source-version", source,
			"--control-route-id", "control", "--route-request-id", "after", "--control-request-id", "healthy", "--prior-request-id", "before",
		})
		if code != 0 {
			t.Fatalf("diagnose exit code %d, stderr %s", code, errOut.String())
		}
		for _, text := range []string{
			"Change: recovery_verified; managed authority, current activation 4",
			"Operation original: applied_live (historical), activation 3",
			"Operation rollback: applied_live (current), activation 4",
			"Persisted source " + source, "History snapshot: snapshot (operation original)",
			"HTTP 200 at " + completed + " (generation 6, request after); upstream response",
		} {
			if !strings.Contains(out.String(), text) {
				t.Errorf("missing %q from:\n%s", text, out)
			}
		}
	})
}

func TestRenderDiagnosisReloadSeparatesStagingAndAuthorityFromServing(t *testing.T) {
	const applyID = "rl_abcdef123456_4"
	for _, tc := range []struct {
		name    string
		receipt adminapi.DiagnosisReload
		want    []string
		absent  string
	}{
		{
			name: "staged candidate is not the serving version",
			receipt: adminapi.DiagnosisReload{
				ApplyID: applyID, ReceiptAvailable: true, State: "terminal", Terminal: true,
				Outcome: adminapi.OutcomeStaged, Mode: "stage_restart", Persisted: true,
				ServingVersion: "ev1:current", ServingRelation: "restart_required",
				PendingRestart: &adminapi.DiagnosisPendingStage{State: "managed_staged", StagedVersion: "ev1:next"},
			},
			want: []string{
				"outcome staged; mode stage_restart",
				"Persisted:  true; published: false; receipt serving_version: ev1:current; current relation: restart_required",
				"Current pending restart:  managed_staged (staged_version ev1:next)",
				"Target:  serving_version ev1:current",
			},
			absent: "serving_version ev1:next",
		},
		{
			name: "file-owned authority does not prove a reload",
			receipt: adminapi.DiagnosisReload{
				ApplyID: applyID, State: "unavailable", ServingRelation: "unknown",
				CurrentAuthority: "file_owned", AuthoritySource: "explicit", AuthorityState: "file_owned_clean",
			},
			want: []string{
				"Apply:  " + applyID + "; exact managed receipt unavailable; current relation: unknown",
				"Current config authority:  file_owned (explicit) · file_owned_clean",
				"Target:  serving_version ev1:current",
			},
			absent: "Persisted:",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			renderDiagnosis(&out, adminapi.Diagnosis{
				Scope:  adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionReload, ApplyID: applyID},
				Target: adminapi.DiagnosisTarget{Kind: "serving", ServingVersion: "ev1:current"},
				Reload: &tc.receipt,
			})
			for _, want := range tc.want {
				if !strings.Contains(out.String(), want) {
					t.Fatalf("missing %q in:\n%s", want, out.String())
				}
			}
			if strings.Contains(out.String(), tc.absent) {
				t.Fatalf("unexpected %q in:\n%s", tc.absent, out.String())
			}
		})
	}
}

func TestRenderDiagnosisInboundSeparatesListenerAndRoutePolicy(t *testing.T) {
	var out bytes.Buffer
	renderDiagnosis(&out, adminapi.Diagnosis{
		Scope: adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionTLS, RouteID: "protected"},
		TLS: &adminapi.DiagnosisTLS{ClientAuth: &adminapi.DiagnosisClientAuth{
			Mode: "request", SharedListener: true, HasProtectedLocations: true,
			RouteRequiresClientCert: new(true), State: "observed",
			Observations: []adminapi.DiagnosisClientAuthObservation{
				{Stage: "handshake", Transport: "tcp", Protocol: "h2", Outcome: "anonymous"},
				{Stage: "http_enforcement", Transport: "tcp", Protocol: "h2", Outcome: "client_certificate_required"},
			},
		}},
	})
	for _, want := range []string{
		"Installed client authentication: request", "Route protected requires a client certificate: true",
		"handshake on tcp h2: anonymous", "http_enforcement on tcp h2: client_certificate_required",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("want %q in:\n%s", want, out.String())
		}
	}
}

func TestRenderDiagnosisBackendTLSWithoutListenerTLS(t *testing.T) {
	var out bytes.Buffer
	renderDiagnosis(&out, adminapi.Diagnosis{
		Scope: adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionBackendTLS},
		BackendTLS: &adminapi.DiagnosisBackendTLS{
			Source: "traffic", Transport: "grpc", PolicySource: "route", CAMode: "file_only",
			ServerName: "backend.fixture", ClientInstalled: true, State: "observed",
			ClientNotBefore: "2026-01-01T00:00:00Z", ClientNotAfter: "2027-01-01T00:00:00Z",
			Observations: []adminapi.DiagnosisBackendTLSObservation{{Member: "backend:443", Source: "traffic", Outcome: "verified_server"}},
		},
	})
	for _, want := range []string{
		"Backend TLS: traffic transport grpc", "client credential installed: true",
		"Expected server name: backend.fixture", "Client credential validity: 2026-01-01T00:00:00Z to 2027-01-01T00:00:00Z",
		"traffic backend:443: verified_server",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("want %q in:\n%s", want, out.String())
		}
	}
}

func TestRenderDiagnosisSeparatesWASMPreflightFromServingFailures(t *testing.T) {
	const digest = "sha256:0123456789abcdef"
	for _, tc := range []struct {
		name   string
		d      adminapi.Diagnosis
		want   string
		absent string
	}{
		{
			name: "serving guest call",
			d: adminapi.Diagnosis{
				Evidence: []adminapi.DiagnosisEvidence{{
					Type: "observed", Source: "access_log.tail", RouteID: "guest-route", Generation: 7,
					Plugin: &adminapi.DiagnosisPluginOutcome{
						Plugin: "guest", Digest: digest, ABI: "v2", Phase: "request", Outcome: "guest_exit",
					},
				}},
			},
			want:   "Observed (access_log.tail):  WASM guest_exit; plugin guest; digest " + digest + "; ABI v2; request phase; route guest-route; generation 7",
			absent: "Rejected WASM candidate:",
		},
		{
			name: "unpublished preflight candidate",
			d: adminapi.Diagnosis{
				Scope: adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionReload},
				Reload: &adminapi.DiagnosisReload{
					ApplyID: "preflight_0123456789abcdef0123456789abcdef", ReceiptAvailable: true,
					State: "terminal", Terminal: true, Mode: "hot", Outcome: adminapi.OutcomeNotApplied,
					FailedPhase: "preflight", ServingRelation: "not_published",
					PluginFailure: &adminapi.DiagnosisPluginFailure{
						Plugin: "guest", Digest: digest, ABI: "v2", Outcome: "module_activation_failed",
					},
				},
			},
			want:   "Rejected WASM candidate:  module_activation_failed; plugin guest; ABI v2; digest " + digest,
			absent: "Observed (access_log.tail):  WASM",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			renderDiagnosis(&out, tc.d)
			if text := out.String(); !strings.Contains(text, tc.want) || strings.Contains(text, tc.absent) {
				t.Fatalf("want %q and no %q in:\n%s", tc.want, tc.absent, text)
			}
		})
	}
}
