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
	"jul/internal/docscorpus"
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
	serverImpl, err := New(client, time.Second, diagnose)
	if err != nil {
		t.Fatal(err)
	}
	server, err := serverImpl.Connect(t.Context(), serverTransport, nil)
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

func testDocsSession(t *testing.T) *mcp.ClientSession {
	t.Helper()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverImpl, err := NewDocsOnly()
	if err != nil {
		t.Fatal(err)
	}
	server, err := serverImpl.Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: "docs-test-client", Version: "1"}, nil).Connect(t.Context(), clientTransport, nil)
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

func promptText(t *testing.T, result *mcp.GetPromptResult) string {
	t.Helper()
	if len(result.Messages) != 1 {
		t.Fatalf("prompt returned %d messages, want one", len(result.Messages))
	}
	content, ok := result.Messages[0].Content.(*mcp.TextContent)
	if !ok {
		t.Fatalf("prompt returned unexpected content type %T", result.Messages[0].Content)
	}
	return content.Text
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
		expected := map[string]bool{"get_status": true, "get_capabilities": true, "search_docs": true}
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
		prompts, err := session.ListPrompts(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		promptNames := make(map[string]bool, len(prompts.Prompts))
		for _, prompt := range prompts.Prompts {
			promptNames[prompt.Name] = true
		}
		for _, name := range []string{"explain_feature", "check_build_compatibility"} {
			if !promptNames[name] {
				t.Errorf("operator prompt %q was not discoverable", name)
			}
		}
		for _, name := range []string{"diagnose_failing_route", "diagnose_cache_outcome"} {
			if promptNames[name] != allowDiagnose {
				t.Errorf("diagnosis prompt %q discovery = %v, allowDiagnose = %v", name, promptNames[name], allowDiagnose)
			}
			if !allowDiagnose {
				if _, err := session.GetPrompt(t.Context(), &mcp.GetPromptParams{Name: name}); err == nil {
					t.Errorf("diagnosis prompt %q was callable without opt-in", name)
				}
			}
		}
		explain, err := session.GetPrompt(t.Context(), &mcp.GetPromptParams{
			Name: "explain_feature", Arguments: map[string]string{"feature": "HTTP/3"},
		})
		if err != nil || !strings.Contains(promptText(t, explain), "search_docs") {
			t.Fatalf("feature explanation prompt = %+v (%v)", explain, err)
		}
		compatibility, err := session.GetPrompt(t.Context(), &mcp.GetPromptParams{
			Name: "check_build_compatibility", Arguments: map[string]string{"feature": "HTTP/3"},
		})
		if err != nil {
			t.Fatal(err)
		}
		compatibilityText := promptText(t, compatibility)
		if !strings.Contains(compatibilityText, "jul://build") ||
			!strings.Contains(compatibilityText, "jul://capabilities") {
			t.Fatalf("compatibility prompt used the wrong mode context: %s", compatibilityText)
		}
		if allowDiagnose {
			routePrompt, err := session.GetPrompt(t.Context(), &mcp.GetPromptParams{
				Name: "diagnose_failing_route",
				Arguments: map[string]string{
					"host": "private-host", "path": "/example", "request_id": "request-id",
					"method": "POST", "scheme": "https", "listen": "127.0.0.1:8443",
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			routeText := promptText(t, routePrompt)
			for _, value := range []string{`"question":"route"`, `"request_id":"request-id"`, `"method":"POST"`, `"scheme":"https"`} {
				if !strings.Contains(routeText, value) {
					t.Errorf("route prompt omitted %s: %s", value, routeText)
				}
			}
			cachePrompt, err := session.GetPrompt(t.Context(), &mcp.GetPromptParams{
				Name:      "diagnose_cache_outcome",
				Arguments: map[string]string{"host": "private-host", "path": "/example", "request_id": "request-id"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if text := promptText(t, cachePrompt); !strings.Contains(text, `"question":"cache"`) ||
				!strings.Contains(text, `"request_id":"request-id"`) {
				t.Errorf("cache prompt did not select cache diagnosis: %s", text)
			}
			pathLevelPrompt, err := session.GetPrompt(t.Context(), &mcp.GetPromptParams{
				Name:      "diagnose_cache_outcome",
				Arguments: map[string]string{"host": "private-host", "path": "/example"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if text := promptText(t, pathLevelPrompt); strings.Contains(text, `"request_id"`) {
				t.Errorf("path-level cache prompt unexpectedly supplied a request ID: %s", text)
			}
			for _, tc := range []struct {
				name      string
				arguments map[string]string
			}{
				{
					name: "diagnose_failing_route",
					arguments: map[string]string{
						"host": "private-host", "path": "/example?query=1", "request_id": "request-id",
					},
				},
				{
					name: "diagnose_cache_outcome",
					arguments: map[string]string{
						"host": "private-host", "path": "/example", "request_id": "not a token",
					},
				},
			} {
				if _, err := session.GetPrompt(t.Context(), &mcp.GetPromptParams{Name: tc.name, Arguments: tc.arguments}); err == nil {
					t.Errorf("prompt %q accepted invalid diagnosis scope", tc.name)
				}
			}
		}
		resources, err := session.ListResources(t.Context(), nil)
		if err != nil || len(resources.Resources) != 3 {
			t.Fatalf("connected resource catalog = %+v (%v)", resources, err)
		}
		resourceURIs := make(map[string]bool, len(resources.Resources))
		for _, resource := range resources.Resources {
			resourceURIs[resource.URI] = true
		}
		for _, uri := range []string{"jul://build", "jul://status", "jul://capabilities"} {
			if !resourceURIs[uri] {
				t.Errorf("connected resource %s was not discoverable", uri)
			}
		}

		status := callTool(t, session, "get_status", nil)
		caps := callTool(t, session, "get_capabilities", nil)
		if status.IsError || caps.IsError || status.StructuredContent == nil || caps.StructuredContent == nil {
			t.Fatal("expected structured read results")
		}
		checkResult(t, status, "jul.mcp.status.v1", "managed", "pending_restart")
		checkResult(t, caps, "jul.mcp.capabilities.v1", "http3")
		build, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "jul://build"})
		if err != nil {
			t.Fatal(err)
		}
		targetStatus, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "jul://status"})
		if err != nil {
			t.Fatal(err)
		}
		targetCaps, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "jul://capabilities"})
		if err != nil {
			t.Fatal(err)
		}
		for _, uri := range []string{"jul://target/status", "jul://target/capabilities"} {
			if _, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri}); err == nil {
				t.Errorf("obsolete resource URI %s remained registered", uri)
			}
		}
		if strings.Contains(build.Contents[0].Text, `"http3":true`) != buildcaps.Compiled().HTTP3 {
			t.Fatalf("build resource did not use this binary's build flags: %s", build.Contents[0].Text)
		}
		checkResult(t, &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: targetStatus.Contents[0].Text}}}, "jul.mcp.status.v1")
		if !strings.Contains(targetCaps.Contents[0].Text, `"http3":true`) {
			t.Fatalf("live target capabilities were not read: %s", targetCaps.Contents[0].Text)
		}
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

func TestMCPDocsOnlyCatalogSearchResourcesAndPrompts(t *testing.T) {
	session := testDocsSession(t)
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 1 || tools.Tools[0].Name != "search_docs" {
		t.Fatalf("docs-only tool catalog = %+v", tools.Tools)
	}
	resources, err := session.ListResources(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(resources.Resources) != 1 {
		t.Fatalf("local resources = %+v", resources.Resources)
	}
	if resources.Resources[0].URI != "jul://build" {
		t.Fatalf("docs-only resource = %s, want jul://build", resources.Resources[0].URI)
	}
	templates, err := session.ListResourceTemplates(t.Context(), nil)
	if err != nil || len(templates.ResourceTemplates) != 1 {
		t.Fatalf("topic resource templates = %+v (%v)", templates, err)
	}
	if templates.ResourceTemplates[0].URITemplate != "jul://docs/{id}" {
		t.Fatalf("documentation URI template = %s", templates.ResourceTemplates[0].URITemplate)
	}

	build, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "jul://build"})
	if err != nil || len(build.Contents) != 1 {
		t.Fatalf("build resource = %+v (%v)", build, err)
	}
	var buildValue map[string]any
	if err := json.Unmarshal([]byte(build.Contents[0].Text), &buildValue); err != nil {
		t.Fatal(err)
	}
	if buildValue["source"] != "local_mcp_binary" || buildValue["schema"] != "jul.mcp.build.v1" {
		t.Fatalf("unexpected local build resource: %+v", buildValue)
	}
	if len(mustJSON(t, build)) > resourceResultLimit {
		t.Fatalf("build resource exceeds %d serialized bytes", resourceResultLimit)
	}
	for _, uri := range []string{"jul://status", "jul://capabilities"} {
		if _, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri}); err == nil {
			t.Fatalf("docs-only mode exposed target resource %s", uri)
		}
	}

	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "search_docs", Arguments: json.RawMessage(`{"query":"How do I start a first reverse proxy?"}`),
	})
	if err != nil || result.IsError || result.StructuredContent == nil {
		t.Fatalf("documentation search = %+v (%v)", result, err)
	}
	structured, err := json.Marshal(result.StructuredContent)
	if err != nil || len(structured) > searchStructuredLimit {
		t.Fatalf("search structured content is %d bytes (%v)", len(structured), err)
	}
	complete, err := json.Marshal(result)
	if err != nil || len(complete) > searchResultLimit {
		t.Fatalf("complete search result is %d bytes (%v)", len(complete), err)
	}
	var search searchResult
	if err := json.Unmarshal(structured, &search); err != nil {
		t.Fatal(err)
	}
	if search.Schema != "jul.mcp.docs.search.v1" || search.Status != "matched" || len(search.Results) == 0 ||
		search.Results[0].Citation.TopicID != search.Results[0].TopicID ||
		search.Results[0].ResourceURI != "jul://docs/"+search.Results[0].TopicID ||
		search.Build.Schema != "jul.mcp.build.v1" || search.Build.Source != "local_mcp_binary" {
		t.Fatalf("search result lacks its status, citation or resource link: %s", structured)
	}
	if strings.Contains(string(structured), `"query"`) {
		t.Fatalf("search response echoed the caller query: %s", structured)
	}
	defaultSearch := callTool(t, session, "search_docs", map[string]string{"query": "HTTP"})
	var defaultResult searchResult
	if err := json.Unmarshal(mustJSON(t, defaultSearch.StructuredContent), &defaultResult); err != nil {
		t.Fatal(err)
	}
	if defaultSearch.IsError || len(defaultResult.Results) != 4 {
		t.Fatalf("default search result count = %d, want four", len(defaultResult.Results))
	}

	topic, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: search.Results[0].ResourceURI})
	if err != nil || len(topic.Contents) != 1 || len(mustJSON(t, topic)) > resourceResultLimit {
		t.Fatalf("topic resource = %+v (%v)", topic, err)
	}
	if !strings.Contains(topic.Contents[0].Text, `"source":"docs/`) ||
		!strings.Contains(topic.Contents[0].Text, `"content":`) {
		t.Fatalf("topic resource omitted citation or source content: %s", topic.Contents[0].Text)
	}
	if _, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "jul://docs/../CHANGELOG"}); err == nil {
		t.Fatal("accepted a non-corpus resource URI")
	}
	prompts, err := session.ListPrompts(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	promptNames := make(map[string]bool, len(prompts.Prompts))
	for _, prompt := range prompts.Prompts {
		promptNames[prompt.Name] = true
	}
	if !promptNames["explain_feature"] {
		t.Error("docs-only feature prompt was not discoverable")
	}
	if promptNames["check_build_compatibility"] {
		t.Error("docs-only mode exposed the connected build compatibility prompt")
	}
	for _, name := range []string{"diagnose_failing_route", "diagnose_cache_outcome"} {
		if promptNames[name] {
			t.Errorf("docs-only mode exposed opt-in prompt %q", name)
		}
	}
	if _, err := session.GetPrompt(t.Context(), &mcp.GetPromptParams{
		Name: "check_build_compatibility", Arguments: map[string]string{"feature": "HTTP/3"},
	}); err == nil {
		t.Fatal("docs-only mode allowed the connected build compatibility prompt")
	}

	prompt, err := session.GetPrompt(t.Context(), &mcp.GetPromptParams{Name: "jul-first-proxy"})
	if err != nil {
		t.Fatal(err)
	}
	if len(mustJSON(t, prompt)) > promptResultLimit || len(prompt.Messages) != 1 {
		t.Fatalf("curated prompt size or shape is invalid: %+v", prompt)
	}
}

func TestMCPDocsOnlyFastCGIGuidance(t *testing.T) {
	session := testDocsSession(t)
	result := callTool(t, session, "search_docs", map[string]string{
		"query": "How do I connect PHP-FPM over a Unix socket and override FastCGI CGI parameters?",
	})
	var search searchResult
	if err := json.Unmarshal(mustJSON(t, result.StructuredContent), &search); err != nil {
		t.Fatal(err)
	}
	if result.IsError || search.Status != "matched" || len(search.Results) == 0 ||
		search.Results[0].TopicID != "config-fastcgi-uwsgi" {
		t.Fatalf("FastCGI search = %+v", search)
	}
	citation := search.Results[0].Citation
	if citation.Source != "docs/configuration.md" || citation.Anchor != "php-fpm-and-cgi-parameters" {
		t.Fatalf("FastCGI provenance = %+v", citation)
	}
	resource, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: search.Results[0].ResourceURI})
	if err != nil || len(resource.Contents) != 1 {
		t.Fatalf("FastCGI resource = %+v (%v)", resource, err)
	}
	for _, fact := range []string{"fastcgi_pass", "unix:/run/php/php-fpm.sock", "fastcgi_params", "uwsgi_pass"} {
		if !strings.Contains(resource.Contents[0].Text, fact) {
			t.Errorf("FastCGI resource omitted %q", fact)
		}
	}
}

func TestMCPDocsOnlyOperatorGuidance(t *testing.T) {
	session := testDocsSession(t)
	for _, tc := range []struct {
		query string
		topic string
		facts []string
	}{
		{"uWSGI Unix socket reconnect connections", "http-uwsgi-setup", []string{"uwsgi_pass", "reconnects per request", "not pooled"}},
		{"route match.headers match.query predicates", "config-request-predicates", []string{"servers.locations.match.headers", "servers.locations.match.query", "ANDed"}},
		{"ordered response_headers add set remove", "config-response-header-operations", []string{"Header.Add", "Header.Set", "Header.Del", "top to bottom"}},
		{"CORS allowed_origins allowed_headers allow_credentials", "config-cors-setup", []string{"[servers.locations.cors]", "not authorization"}},
		{"response_headers Vary cache Content-Encoding validation", "config-response-header-validation", []string{"Any `Vary` operation is rejected", "cache = true", "Content-Encoding", "compression owns it"}},
		{"CORS wildcard allowed_origins denied preflight", "config-cors-matching", []string{"forbids", "allow_credentials = true", "204", "denied ones fall through"}},
		{"match.headers malformed query escapes Host", "config-request-predicate-constraints", []string{"never comma-joined", "trusted_proxies", "not a 400"}},
		{"global.reload_timeout not_applied applied_degraded", "config-global", []string{"currently serving", "Before Publish", "not_applied", "applied_degraded", "timed_out_phase"}},
		{"download_pacing rate_bytes_per_second burst_bytes", "download-response-configuration", []string{"[download_pacing]", "enabled = true", "rate_bytes_per_second", "burst_bytes"}},
		{"systemd MemoryMax GOMEMLIMIT LimitNOFILE", "deployment-resource-limits", []string{"MemoryMax", "GOMEMLIMIT", "LimitNOFILE", "--memory"}},
		{"inspection governor max_buffered_bytes max_concurrent_evaluations", "config-inspection-governor", []string{"[global.inspection]", "evaluation_queue_timeout", "observe", "enforce"}},
		{"passive health EMFILE retry_on circuit_on", "upstreams-passive-health-attribution", []string{"EMFILE", "ENFILE", "proxy_overloaded", "neutral", "half-open"}},
		{"admin.tls.client_auth client certificates token RBAC restart", "config-admin-mtls-setup", []string{"[admin.tls.client_auth]", "restart-required", "token", "RBAC"}},
		{"serve HTTPS with my own certificate private key", "acme-static-certificate", []string{"[servers.tls]", "cert", "key", "server_names"}},
		{"gzip Accept-Encoding Content-Encoding", "compression-gzip-core", []string{"encoders", "gzip", "Accept-Encoding", "uncompressed"}},
		{"retry request jul diagnose --request-id", "upstreams-rollout-and-rollback-for-retry-on-and-circuit-on", []string{"jul diagnose", "--request-id", "observability:read"}},
		{"static certificate client_auth reload", "acme-certificate-reload-semantics", []string{"Static `cert`/`key`", "Hot reload", "admin listener client auth remains restart-bound"}},
	} {
		t.Run(tc.topic, func(t *testing.T) {
			result := callTool(t, session, "search_docs", map[string]string{"query": tc.query})
			var search searchResult
			if err := json.Unmarshal(mustJSON(t, result.StructuredContent), &search); err != nil {
				t.Fatal(err)
			}
			if result.IsError || search.Status != "matched" {
				t.Fatalf("core documentation search = %+v", search)
			}
			for _, hit := range search.Results {
				if hit.TopicID != tc.topic {
					continue
				}
				resource, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: hit.ResourceURI})
				if err != nil || len(resource.Contents) != 1 {
					t.Fatalf("operator resource = %+v (%v)", resource, err)
				}
				var topic struct {
					Content string `json:"content"`
				}
				if err := json.Unmarshal([]byte(resource.Contents[0].Text), &topic); err != nil {
					t.Fatal(err)
				}
				for _, fact := range tc.facts {
					if !strings.Contains(topic.Content, fact) {
						t.Errorf("resource omitted %q", fact)
					}
				}
				return
			}
			t.Fatalf("operator topic %q not found: %+v", tc.topic, search)
		})
	}
}

func TestMCPDocsOnlyStreamCapabilityFiltering(t *testing.T) {
	if buildcaps.Compiled().StreamProxy {
		t.Skip("stream proxy is compiled into this test binary")
	}
	session := testDocsSession(t)
	result := callTool(t, session, "search_docs", map[string]string{
		"query": "How do I enable TCP stream PROXY protocol with trusted_proxies?",
	})
	var search searchResult
	if err := json.Unmarshal(mustJSON(t, result.StructuredContent), &search); err != nil {
		t.Fatal(err)
	}
	if result.IsError || search.Status != "required_capability_not_compiled" ||
		len(search.Results) != 0 || strings.Join(search.MissingCapabilities, ",") != "stream_proxy" {
		t.Fatalf("unavailable stream documentation = %+v", search)
	}
}

func TestMCPSearchStrictInputAndUnavailableFeatures(t *testing.T) {
	session := testDocsSession(t)
	for _, raw := range []string{
		`{"query":"proxy","extra":true}`,
		`{"query":"proxy","query":"other"}`,
		`{"query":"proxy","max_results":0}`,
		`{"query":"proxy","max_results":5}`,
		`{"query":""}`,
		`{"query":3}`,
		`[]`,
	} {
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "search_docs", Arguments: json.RawMessage(raw)})
		if err != nil || !result.IsError {
			t.Errorf("search accepted invalid input %s: %+v (%v)", raw, result, err)
		}
	}
	if result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "search_docs"}); err == nil && !result.IsError {
		t.Fatal("search accepted missing arguments")
	}
	if buildcaps.Compiled().HTTP3 {
		t.Skip("HTTP/3 is compiled into this test binary")
	}
	result := callTool(t, session, "search_docs", map[string]string{"query": "How do I enable HTTP/3?"})
	encoded := mustJSON(t, result.StructuredContent)
	if result.IsError || !strings.Contains(string(encoded), `"status":"required_capability_not_compiled"`) ||
		!strings.Contains(string(encoded), `"missing_capabilities":["http3"]`) ||
		strings.Contains(string(encoded), "Enable HTTP/3 over QUIC") {
		t.Fatalf("unavailable-feature search leaked a gated excerpt: %s", encoded)
	}
	alternatives := callTool(t, session, "search_docs", map[string]string{"query": "How do I enable HTTP/2 or HTTP/3?"})
	alternativesJSON := mustJSON(t, alternatives.StructuredContent)
	if alternatives.IsError || !strings.Contains(string(alternativesJSON), `"status":"matched"`) ||
		!strings.Contains(string(alternativesJSON), `"missing_capabilities":["http3"]`) ||
		!strings.Contains(string(alternativesJSON), "HTTP/2") ||
		strings.Contains(string(alternativesJSON), "Enable HTTP/3 over QUIC") {
		t.Fatalf("search lost supported HTTP alternatives or leaked gated material: %s", alternativesJSON)
	}
	gpu := callTool(t, session, "search_docs", map[string]string{"query": "How do I enable GPU scheduling?"})
	gpuJSON := mustJSON(t, gpu.StructuredContent)
	if gpu.IsError || !strings.Contains(string(gpuJSON), `"status":"no_matches"`) ||
		strings.Contains(string(gpuJSON), `"results"`) {
		t.Fatalf("unrelated action-word search returned a misleading result: %s", gpuJSON)
	}
	punctuationQuery := strings.Repeat("?!, / ", 300)
	punctuation := callTool(t, session, "search_docs", map[string]string{"query": punctuationQuery})
	punctuationJSON := mustJSON(t, punctuation.StructuredContent)
	if punctuation.IsError || len(punctuationJSON) > searchStructuredLimit ||
		len(mustJSON(t, punctuation)) > searchResultLimit ||
		strings.Contains(string(punctuationJSON), punctuationQuery) {
		t.Fatalf("valid punctuation query exceeded or was echoed in the result: %s", punctuationJSON)
	}
	if buildcaps.Compiled().Importer {
		t.Skip("NGINX importer is compiled into this test binary")
	}
	prompt, err := session.GetPrompt(t.Context(), &mcp.GetPromptParams{Name: "jul-nginx-importer"})
	if err != nil {
		t.Fatal(err)
	}
	promptJSON := mustJSON(t, prompt)
	corpus, err := docscorpus.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	importer, ok := corpus.Topic("nginx-importer")
	if !ok {
		t.Fatal("curated corpus omitted the importer topic")
	}
	if strings.Contains(string(promptJSON), importer.Content) ||
		!strings.Contains(string(promptJSON), "importer") {
		t.Fatalf("curated prompt leaked disabled feature content or omitted its gate: %s", promptJSON)
	}
	if _, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "jul://docs/nginx-importer"}); err == nil {
		t.Fatal("read an uncompiled feature's documentation resource")
	}
}

func TestLocalBuildProjectionKeepsVersionWithoutUnpinnedCommit(t *testing.T) {
	identity := docscorpus.BuildIdentity{
		Version: "dev", Commit: "untrusted-revision", SourcePinned: false, Dirty: false,
		OS: "linux", Arch: "amd64", ManifestDigest: "corpus",
		Capabilities: map[string]bool{"mcp": true},
	}
	projection := currentBuildProjection(identity)
	encoded := mustJSON(t, projection)
	if strings.Contains(string(encoded), "untrusted-revision") || projection.Version != "dev" ||
		!strings.Contains(string(encoded), `"version":"dev"`) ||
		projection.SourcePinned {
		t.Fatalf("un-pinned source metadata projected incorrectly: %s", encoded)
	}
	identity.SourcePinned = true
	projection = currentBuildProjection(identity)
	if projection.Commit != identity.Commit || projection.Version != identity.Version {
		t.Fatalf("pinned build metadata omitted: %+v", projection)
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}
