// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build mcp

package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"jul/internal/adminapi"
	"jul/internal/docscorpus"
)

func TestDecodeSearchInputBoundsAndJSONShape(t *testing.T) {
	for _, raw := range []string{
		"",
		strings.Repeat(" ", 4097),
		`{"query":"proxy"} trailing`,
		`{"query":"proxy"`,
		`{"max_results":2}`,
		`{"query":"   "}`,
		`{"query":"` + strings.Repeat("x", 2049) + `"}`,
		`{"query":"proxy","max_results":1.5}`,
		`{"query":"proxy","max_results":null}`,
	} {
		if _, err := decodeSearchInput(json.RawMessage(raw)); err == nil {
			t.Errorf("accepted invalid search input %q", raw)
		}
	}
	input, err := decodeSearchInput(json.RawMessage(`{"query":"proxy","max_results":2}`))
	if err != nil || input.Query != "proxy" || input.MaxResults == nil || *input.MaxResults != 2 {
		t.Fatalf("valid search input = %+v (%v)", input, err)
	}
	query := strings.Repeat("x", 714)
	literal := json.RawMessage(`{"query":"` + query + `"}`)
	escaped := json.RawMessage(`{"query":"` + strings.Repeat(`\u0078`, len(query)) + `"}`)
	if len(escaped) <= 4096 {
		t.Fatal("escaped input did not exceed the former raw JSON limit")
	}
	for _, raw := range []json.RawMessage{literal, escaped} {
		got, err := decodeSearchInput(raw)
		if err != nil || got.Query != query {
			t.Fatalf("equivalent search input was rejected or changed: query bytes %d, error %v", len(got.Query), err)
		}
	}
	if _, err := decodeSearchInput(json.RawMessage{0xff}); err == nil {
		t.Fatal("accepted invalid UTF-8 input")
	}
}

func TestBoundedSearchResultAndResourceBounds(t *testing.T) {
	corpus, err := docscorpus.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	topics := corpus.Topics()
	hits := make([]docscorpus.SearchHit, 0, 4)
	for _, topic := range topics[:4] {
		hits = append(hits, docscorpus.SearchHit{Topic: topic, Excerpt: strings.Repeat("é phrase ", 500)})
	}
	identity := docscorpus.BuildIdentity{Capabilities: map[string]bool{}}
	call, err := boundedSearchResult("matched", hits, nil, corpus, identity)
	if err != nil {
		t.Fatal(err)
	}
	structured, err := json.Marshal(call.StructuredContent)
	if err != nil || len(structured) > searchStructuredLimit {
		t.Fatalf("structured search result is too large: %d (%v)", len(structured), err)
	}
	serialized, err := json.Marshal(call)
	if err != nil || len(serialized) > searchResultLimit {
		t.Fatalf("complete search result is too large: %d (%v)", len(serialized), err)
	}
	if !strings.Contains(string(structured), `"truncated":true`) || !json.Valid(structured) {
		t.Fatalf("bounded result did not report truncation consistently: %s", structured)
	}
	if _, err := boundedSearchResult("matched", []docscorpus.SearchHit{{Topic: docscorpus.Topic{ID: "unknown"}}}, nil, corpus, identity); err == nil {
		t.Fatal("accepted a search hit without a corpus citation")
	}

	value := topicResource{
		Schema: "jul.mcp.documentation-topic.v1",
		Citation: docscorpus.SourceReference{
			TopicID: "proxy", Heading: "Proxy", Source: "docs/proxy.md",
		},
		Content: strings.Repeat("é", 10_000),
	}
	resource, err := boundedResourceResult("jul://docs/proxy", value)
	if err != nil {
		t.Fatal(err)
	}
	resourceJSON, err := json.Marshal(resource)
	if err != nil || len(resourceJSON) > resourceResultLimit {
		t.Fatalf("bounded resource is too large: %d (%v)", len(resourceJSON), err)
	}
	if !strings.Contains(resource.Contents[0].Text, `"truncated":true`) {
		t.Fatalf("resource did not report clipped content: %s", resource.Contents[0].Text)
	}
	value.Citation.Heading = strings.Repeat("x", 5000)
	if _, err := boundedResourceResult("jul://docs/proxy", value); err == nil {
		t.Fatal("accepted resource metadata beyond the protocol budget")
	}
	if got, truncated := truncateExcerpt("é", 1); got != "" || !truncated {
		t.Fatalf("short UTF-8 excerpt truncation = %q, %v", got, truncated)
	}
}

func TestBoundedPromptAndTopicURIValidation(t *testing.T) {
	result, err := boundedPromptResult(docscorpus.Question{
		ID: "proxy", Text: "How do I configure a proxy?",
	}, []docscorpus.Topic{{
		ID: "proxy", Source: "docs/proxy.md", Anchor: "proxy",
		Content: strings.Repeat("proxy guidance ", 1000),
	}}, []string{"waf"})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(result)
	if err != nil || len(encoded) > promptResultLimit {
		t.Fatalf("bounded prompt is too large: %d (%v)", len(encoded), err)
	}
	if !strings.Contains(string(encoded), "Excerpt truncated: true") ||
		!strings.Contains(string(encoded), "waf") {
		t.Fatalf("prompt omitted truncation or missing-capability context: %s", encoded)
	}
	if _, err := boundedPromptResult(docscorpus.Question{ID: strings.Repeat("x", 5000)}, nil, nil); err == nil {
		t.Fatal("accepted prompt metadata beyond the protocol budget")
	}

	corpus, err := docscorpus.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	for _, uri := range []string{
		"relative/topic", "https://docs/topics/first-proxy",
		"jul://other/first-proxy", "jul://docs/other/first-proxy",
		"jul://docs/topics/first-proxy", "jul://docs/not-valid",
		"jul://docs/first-proxy?x=1", "jul://docs/first-proxy#section",
		"jul://docs/a/b", "jul://docs/%2e%2e",
	} {
		if _, ok := topicForURI(corpus, uri); ok {
			t.Errorf("accepted invalid documentation URI %q", uri)
		}
	}
	if _, ok := topicForURI(corpus, "jul://docs/first-proxy"); !ok {
		t.Fatal("rejected a valid topic resource URI")
	}
}

func TestDocumentationResourceErrorsAndConnectedInitialization(t *testing.T) {
	if _, err := New(nil, time.Second, false); err == nil {
		t.Fatal("constructed connected mode without its required target client")
	}

	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	addJSONResource(server, "jul://test/error", "error", "error", func(context.Context) (any, error) {
		return nil, errors.New("expected read failure")
	})
	addJSONResource(server, "jul://test/marshal", "marshal", "marshal", func(context.Context) (any, error) {
		return make(chan int), nil
	})
	addJSONResource(server, "jul://test/large", "large", "large", func(context.Context) (any, error) {
		return map[string]string{"value": strings.Repeat("x", resourceResultLimit*2)}, nil
	})
	session := connectServer(t, server)
	for _, uri := range []string{"jul://test/error", "jul://test/marshal", "jul://test/large"} {
		if _, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri}); err == nil {
			t.Errorf("resource %s did not return its failure", uri)
		}
	}

	client := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		respond(t, w, adminapi.Envelope{})
	})
	server = mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	registerTargetResources(server, client, time.Second)
	session = connectServer(t, server)
	if _, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "jul://status"}); err == nil {
		t.Fatal("target status resource hid an API failure")
	}
}

func connectServer(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	running, err := server.Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = running.Close() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: "helper-client", Version: "1"}, nil).Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}
