// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build mcp

package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"jul/internal/adminapi"
	"jul/internal/adminclient"
	"jul/internal/buildcaps"
)

func testClient(t *testing.T, handler http.HandlerFunc) *adminclient.Client {
	t.Helper()
	httpServer := httptest.NewServer(handler)
	t.Cleanup(httpServer.Close)
	client, err := adminclient.New(adminclient.Config{Endpoint: httpServer.URL, Token: "test-reader", Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func testSession(t *testing.T, client *adminclient.Client, diagnose bool) *mcp.ClientSession {
	t.Helper()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	server, err := New(client, time.Second, diagnose).Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil).Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func callTool(t *testing.T, session *mcp.ClientSession, name string, args any) *mcp.CallToolResult {
	t.Helper()
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func checkResult(t *testing.T, result *mcp.CallToolResult, containing ...string) {
	t.Helper()
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range containing {
		if !strings.Contains(string(data), s) {
			t.Errorf("missing %q in result %s", s, data)
		}
	}
	for _, forbidden := range []string{"private-target", "private-boot", "private-summary", "private-host", "private-log", "test-reader"} {
		if strings.Contains(string(data), forbidden) {
			t.Errorf("result contains deployment detail %q", forbidden)
		}
	}
}

func statusResponse() adminapi.StatusResponse {
	return adminapi.StatusResponse{
		Ready: true, ServingVersion: "private-target", BootID: "private-boot",
		AuthorityState: adminapi.AuthorityState{ConfigAuthority: "managed"},
		Drift:          adminapi.DriftState{Detected: true, DiskParseError: "private-log"},
		PendingRestart: adminapi.PendingRestartState{Pending: true},
	}
}

func nativeFinding() adminapi.Diagnosis {
	return adminapi.Diagnosis{
		Schema: adminapi.DiagnosisSchemaV1, Code: adminapi.DiagnosisRouteSelectionObserved,
		Conclusion: adminapi.ConclusionObserved, Summary: "private-summary",
		Scope:     adminapi.DiagnosisScope{Host: "private-host"},
		Freshness: adminapi.DiagnosisFreshness{State: "current"},
		Target:    adminapi.DiagnosisTarget{Kind: "serving", ServingVersion: "private-target", BootID: "private-boot"},
		Evidence:  []adminapi.DiagnosisEvidence{{Type: "simulated", Source: "router.explain", Selected: &adminapi.DiagnosisSelection{}}},
	}
}

func respond(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Error(err)
	}
}

func TestMCPReadOnlyCatalogAndProjections(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer test-reader" {
			t.Error("native request omitted the configured credential")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/status":
			respond(t, w, statusResponse())
		case "GET /api/v1/capabilities":
			respond(t, w, adminapi.CapabilitiesResponse{ConfigSchemaVersion: 1, Build: buildcaps.Flags{HTTP3: true}, BootID: "private-boot"})
		case "POST /api/v1/diagnose":
			var request adminapi.DiagnoseRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Target == nil ||
				request.Target.ServingVersion != "private-target" || request.Target.BootID != "private-boot" ||
				request.Host != "private-host" || request.Path != "/example" || request.RequestID != "request-id" ||
				request.Listen != "127.0.0.1:8443" {
				t.Errorf("diagnosis was not bound to the configured native target: %+v, %v", request, err)
			}
			respond(t, w, nativeFinding())
		default:
			t.Errorf("unexpected native operation %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	for _, allowDiagnose := range []bool{false, true} {
		session := testSession(t, client, allowDiagnose)
		result, err := session.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		expected := map[string]bool{"get_status": true, "get_capabilities": true}
		if allowDiagnose {
			expected["diagnose_request"] = true
		}
		if len(result.Tools) != len(expected) {
			t.Fatalf("got %d tools, want %d", len(result.Tools), len(expected))
		}
		for _, tool := range result.Tools {
			if !expected[tool.Name] || tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
				t.Fatalf("unexpected tool: %+v", tool)
			}
		}

		status := callTool(t, session, "get_status", nil)
		caps := callTool(t, session, "get_capabilities", nil)
		if status.IsError || caps.IsError || status.StructuredContent == nil || caps.StructuredContent == nil {
			t.Fatal("expected structured read results")
		}
		checkResult(t, status, "jul.mcp.status.v1", "managed", "pending_restart")
		checkResult(t, caps, "jul.mcp.capabilities.v1", "http3")
		if allowDiagnose {
			missingID := callTool(t, session, "diagnose_request", map[string]string{"host": "private-host", "path": "/example"})
			if !missingID.IsError {
				t.Fatal("route diagnosis accepted a missing request ID")
			}
			checkResult(t, missingID, "route diagnosis requires an existing request ID")
			input := map[string]string{"host": "private-host", "path": "/example", "request_id": "request-id", "listen": "127.0.0.1:8443"}
			finding := callTool(t, session, "diagnose_request", input)
			if finding.IsError || finding.StructuredContent == nil {
				t.Fatalf("expected structured finding: %+v", finding)
			}

			checkResult(t, finding, "route.selection_observed", "route_selection")
			input["endpoint"] = "https://unconfigured.invalid"
			rejected, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "diagnose_request", Arguments: input})
			if err == nil && !rejected.IsError {
				t.Fatal("accepted a tool-selected endpoint")
			}
		} else {
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "diagnose_request"})
			if err == nil && !result.IsError {
				t.Fatal("diagnosis was callable without opt-in")
			}
		}
	}
}

func TestMCPDiagnoseRejectsInvalidScopeBeforeNativeRead(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("invalid scope reached the native admin API")
		w.WriteHeader(http.StatusInternalServerError)
	})
	session := testSession(t, client, true)
	for _, tc := range []struct{ name, field, value string }{
		{"host length", "host", strings.Repeat("a", 262)},
		{"host bytes", "host", strings.Repeat("\u00e9", 131)},
		{"path length", "path", "/" + strings.Repeat("a", 2048)},
		{"path bytes", "path", "/" + strings.Repeat("\u00e9", 1024)},
		{"query", "path", "/example?query=1"},
		{"method length", "method", strings.Repeat("A", 17)},
		{"method syntax", "method", "G3T"},
		{"listen bytes", "listen", strings.Repeat("\u00e9", 131)},
		{"request ID syntax", "request_id", "not a token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := map[string]string{"host": "example.test", "path": "/example", "request_id": "request-id"}
			input[tc.field] = tc.value
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "diagnose_request", Arguments: input})
			if err == nil && !result.IsError {
				t.Fatal("accepted invalid scope")
			}
		})
	}
}

func TestMCPDiagnosisFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name, reason  string
		modifyStatus  func(*adminapi.StatusResponse)
		modifyFinding func(*adminapi.Diagnosis)
		httpStatus    int
	}{
		{name: "permission refused", reason: "access to the requested evidence was denied", modifyFinding: func(d *adminapi.Diagnosis) { d.Code = adminapi.DiagnosisPermissionDenied }},
		{name: "target changed", reason: "the Jul serving target changed during diagnosis", modifyFinding: func(d *adminapi.Diagnosis) { d.Target.BootID = "another-boot" }},
		{name: "stale", reason: "the Jul finding is stale or unsupported", modifyFinding: func(d *adminapi.Diagnosis) { d.Freshness.State = "stale" }},
		{name: "unverifiable target", reason: "could not verify the Jul serving target", modifyStatus: func(s *adminapi.StatusResponse) { s.BootID = "" }},
		{name: "native HTTP error", reason: "access to this Jul operation was denied", httpStatus: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/status" {
					status := statusResponse()
					if tc.modifyStatus != nil {
						tc.modifyStatus(&status)
					}
					respond(t, w, status)
					return
				}
				if tc.modifyStatus != nil {
					t.Error("diagnosis ran without a verifiable target")
				}
				if tc.httpStatus != 0 {
					w.WriteHeader(tc.httpStatus)
					respond(t, w, map[string]any{"error": map[string]string{"code": "forbidden", "message": "private-log"}})
					return
				}
				finding := nativeFinding()
				tc.modifyFinding(&finding)
				respond(t, w, finding)
			})
			session := testSession(t, client, true)
			result := callTool(t, session, "diagnose_request", map[string]string{"host": "example.test", "path": "/", "request_id": "request-id"})
			if !result.IsError || result.StructuredContent != nil {
				t.Fatalf("expected a refusal without a finding: %+v", result)
			}
			checkResult(t, result, tc.reason)
		})
	}
}

func TestMCPReadErrorUsesClosedMessages(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{context.Canceled, "read from Jul was canceled"},
		{context.DeadlineExceeded, "read from Jul timed out"},
		{&adminclient.APIError{Status: http.StatusUnauthorized}, "authentication required by Jul"},
		{&adminclient.APIError{Status: http.StatusTooManyRequests}, "read limit reached in Jul"},
		{&adminclient.APIError{Status: http.StatusBadRequest}, "input was refused by Jul"},
		{errors.New("private-log"), "could not complete the read from Jul"},
	} {
		if got := readError(tc.err).Error(); got != tc.want {
			t.Errorf("readError(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
