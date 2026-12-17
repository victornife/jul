// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build mcp

package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"jul/internal/adminapi"
	"jul/internal/adminclient"
	"jul/internal/docscorpus"
)

const (
	searchSchema = `{
		"type":"object",
		"additionalProperties":false,
		"required":["query"],
		"properties":{
			"query":{"type":"string","minLength":1,"maxLength":2048},
			"max_results":{"type":"integer","minimum":1,"maximum":4}
		}
	}`
	searchStructuredLimit = 4096
	searchResultLimit     = 12 << 10
	resourceResultLimit   = 4096
	promptResultLimit     = 4096
)

type buildResult struct {
	Schema       string          `json:"schema"`
	Source       string          `json:"source"`
	Version      string          `json:"version,omitempty"`
	Commit       string          `json:"commit,omitempty"`
	SourcePinned bool            `json:"source_pinned"`
	Dirty        bool            `json:"dirty"`
	OS           string          `json:"os"`
	Arch         string          `json:"arch"`
	CorpusDigest string          `json:"corpus_digest"`
	Capabilities map[string]bool `json:"capabilities"`
}

type searchInput struct {
	Query      string `json:"query"`
	MaxResults *int   `json:"max_results,omitempty"`
}

type searchResult struct {
	Schema              string      `json:"schema"`
	Status              string      `json:"status"`
	Query               string      `json:"query"`
	Results             []searchHit `json:"results,omitempty"`
	MissingCapabilities []string    `json:"missing_capabilities,omitempty"`
	Truncated           bool        `json:"truncated"`
}

type searchHit struct {
	TopicID     string                     `json:"topic_id"`
	Heading     string                     `json:"heading"`
	Excerpt     string                     `json:"excerpt"`
	Truncated   bool                       `json:"truncated"`
	Citation    docscorpus.SourceReference `json:"citation"`
	ResourceURI string                     `json:"resource_uri"`
}

type topicResource struct {
	Schema    string                     `json:"schema"`
	Citation  docscorpus.SourceReference `json:"citation"`
	Content   string                     `json:"content"`
	Truncated bool                       `json:"truncated"`
}

func newDocumentationServer(client *adminclient.Client, timeout time.Duration, connected bool) (*mcp.Server, error) {
	corpus, err := docscorpus.LoadEmbedded()
	if err != nil {
		return nil, err
	}
	identity := docscorpus.CurrentBuildIdentity("Jul")
	identity.ManifestDigest = corpus.Digest()
	searchIndex := docscorpus.NewSearchIndex(corpus.Topics())

	server := mcp.NewServer(&mcp.Implementation{Name: "jul", Version: "1.0.0"}, nil)
	registerDocumentation(server, corpus, identity, searchIndex)
	if connected {
		if client == nil {
			return nil, errors.New("connected MCP server requires a configured Jul client")
		}
		registerTargetResources(server, client, timeout)
	}
	return server, nil
}

func registerDocumentation(server *mcp.Server, corpus *docscorpus.Corpus, identity docscorpus.BuildIdentity, searchIndex *docscorpus.SearchIndex) {
	localBuild := currentBuildProjection(identity)
	addJSONResource(server, "jul://build", "build", "Build identity and compile-time capabilities of this local MCP binary.", func(context.Context) (any, error) {
		return localBuild, nil
	})
	addJSONResource(server, "jul://capabilities", "local-capabilities", "Optional features compiled into this local MCP binary.", func(context.Context) (any, error) {
		return map[string]any{"schema": "jul.mcp.local-capabilities.v1", "capabilities": identity.Capabilities}, nil
	})
	server.AddResourceTemplate(&mcp.ResourceTemplate{
		Name: "documentation-topic", Title: "Jul documentation topic",
		Description: "Read a curated, embedded documentation topic from this local Jul binary.",
		MIMEType:    "application/json", URITemplate: "jul://docs/topics/{id}",
	}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		topic, ok := topicForURI(corpus, req.Params.URI)
		if !ok || !docscorpus.TopicAllowed(topic, identity.Capabilities) {
			return nil, mcp.ResourceNotFoundError(req.Params.URI)
		}
		value := topicResource{
			Schema:   "jul.mcp.documentation-topic.v1",
			Citation: docscorpus.SourceReferenceForTopic(topic, identity),
			Content:  topic.Content,
		}
		result, err := boundedResourceResult(req.Params.URI, value)
		if err != nil {
			return nil, err
		}
		return result, nil
	})
	registerSearchTool(server, corpus, identity, searchIndex)
	registerCuratedPrompts(server, corpus, identity)
}

func currentBuildProjection(identity docscorpus.BuildIdentity) buildResult {
	projection := buildResult{
		Schema: "jul.mcp.build.v1", Source: "local_mcp_binary",
		SourcePinned: identity.SourcePinned && !identity.Dirty,
		Dirty:        identity.Dirty, OS: identity.OS, Arch: identity.Arch,
		CorpusDigest: identity.ManifestDigest, Capabilities: identity.Capabilities,
	}
	if projection.SourcePinned {
		projection.Version = identity.Version
		projection.Commit = identity.Commit
	}
	return projection
}

func registerSearchTool(server *mcp.Server, corpus *docscorpus.Corpus, identity docscorpus.BuildIdentity, index *docscorpus.SearchIndex) {
	server.AddTool(&mcp.Tool{
		Name: "search_docs", Title: "Search Jul documentation",
		Description: "Search the local curated documentation corpus. Results cite their source and link to a readable topic resource.",
		InputSchema: json.RawMessage(searchSchema),
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		input, err := decodeSearchInput(req.Params.Arguments)
		if err != nil {
			return errorToolResult("invalid search input"), nil
		}
		maxResults := 3
		if input.MaxResults != nil {
			maxResults = *input.MaxResults
		}
		hits, missing := index.Search(input.Query, maxResults, identity.Capabilities)
		status := "matched"
		if len(missing) > 0 {
			status = "unsupported"
		} else if len(hits) == 0 {
			status = "no_matches"
		}
		return boundedSearchResult(input.Query, status, hits, missing, corpus, identity)
	})
}

func decodeSearchInput(raw json.RawMessage) (searchInput, error) {
	if len(raw) == 0 || len(raw) > 4096 || !utf8.Valid(raw) {
		return searchInput{}, errors.New("invalid input size or encoding")
	}
	var input searchInput
	decoder := json.NewDecoder(bytes.NewReader(raw))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return searchInput{}, errors.New("search input must be an object")
	}
	seen := make(map[string]struct{}, 2)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return searchInput{}, err
		}
		key, ok := token.(string)
		if !ok || key != "query" && key != "max_results" {
			return searchInput{}, errors.New("unknown search input field")
		}
		if _, duplicate := seen[key]; duplicate {
			return searchInput{}, errors.New("duplicate search input field")
		}
		seen[key] = struct{}{}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return searchInput{}, err
		}
		switch key {
		case "query":
			if err := json.Unmarshal(value, &input.Query); err != nil {
				return searchInput{}, errors.New("query must be a string")
			}
		case "max_results":
			var maxResults int
			if err := json.Unmarshal(value, &maxResults); err != nil {
				return searchInput{}, errors.New("max_results must be an integer")
			}
			input.MaxResults = &maxResults
		}
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') {
		return searchInput{}, errors.New("search input object is incomplete")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return searchInput{}, errors.New("trailing input")
	}
	if !utf8.ValidString(input.Query) || len(input.Query) == 0 || len(input.Query) > 2048 || strings.TrimSpace(input.Query) == "" {
		return searchInput{}, errors.New("query must contain 1 to 2048 UTF-8 bytes")
	}
	if input.MaxResults != nil && (*input.MaxResults < 1 || *input.MaxResults > 4) {
		return searchInput{}, errors.New("max_results must be between 1 and 4")
	}
	return input, nil
}

func boundedSearchResult(query, status string, hits []docscorpus.SearchHit, missing []string, corpus *docscorpus.Corpus, identity docscorpus.BuildIdentity) (*mcp.CallToolResult, error) {
	maxExcerpt := 1024
	omitted := false
	for {
		result := searchResult{
			Schema: "jul.mcp.search.v1", Status: status, Query: query,
			MissingCapabilities: append([]string(nil), missing...),
			Results:             make([]searchHit, 0, len(hits)),
			Truncated:           omitted,
		}
		for _, hit := range hits {
			topic, ok := corpus.Topic(hit.Topic.ID)
			if !ok {
				return nil, fmt.Errorf("search index returned unknown documentation topic %q", hit.Topic.ID)
			}
			excerpt, truncated := truncateExcerpt(hit.Excerpt, maxExcerpt)
			result.Results = append(result.Results, searchHit{
				TopicID: hit.Topic.ID, Heading: hit.Topic.Heading, Excerpt: excerpt,
				Truncated:   truncated,
				Citation:    docscorpus.SourceReferenceForTopic(topic, identity),
				ResourceURI: "jul://docs/topics/" + topic.ID,
			})
			result.Truncated = result.Truncated || truncated
		}
		structured, err := json.Marshal(result)
		if err != nil {
			return nil, err
		}
		if len(structured) <= searchStructuredLimit {
			call := &mcp.CallToolResult{
				StructuredContent: result,
				Content:           []mcp.Content{&mcp.TextContent{Text: string(structured)}},
			}
			for _, entry := range result.Results {
				call.Content = append(call.Content, &mcp.ResourceLink{
					URI: entry.ResourceURI, Name: entry.TopicID, Title: entry.Heading,
					MIMEType: "application/json",
				})
			}
			serialized, err := json.Marshal(call)
			if err != nil {
				return nil, err
			}
			if len(serialized) <= searchResultLimit {
				return call, nil
			}
		}
		if maxExcerpt > 32 {
			maxExcerpt /= 2
			continue
		}
		if len(hits) > 0 {
			hits = hits[:len(hits)-1]
			omitted = true
			continue
		}
		return nil, errors.New("search result metadata exceeds the configured byte limit")
	}
}

func truncateExcerpt(text string, maxBytes int) (string, bool) {
	if len(text) <= maxBytes {
		return text, false
	}
	if maxBytes <= 3 {
		return docscorpus.TruncateUTF8(text, maxBytes), true
	}
	prefix := docscorpus.TruncateUTF8(text, maxBytes-3)
	if at := strings.LastIndexByte(prefix, ' '); at >= maxBytes/2 {
		prefix = prefix[:at]
	}
	return prefix + "...", true
}

func topicForURI(corpus *docscorpus.Corpus, rawURI string) (docscorpus.Topic, bool) {
	parsed, err := url.Parse(rawURI)
	if err != nil || parsed.Scheme != "jul" || parsed.Host != "docs" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery ||
		parsed.Fragment != "" || parsed.Opaque != "" {
		return docscorpus.Topic{}, false
	}
	const prefix = "/topics/"
	if !strings.HasPrefix(parsed.Path, prefix) {
		return docscorpus.Topic{}, false
	}
	id := strings.TrimPrefix(parsed.Path, prefix)
	if strings.Contains(id, "/") || !docscorpus.ValidID(id) {
		return docscorpus.Topic{}, false
	}
	return corpus.Topic(id)
}

func boundedResourceResult(uri string, value topicResource) (*mcp.ReadResourceResult, error) {
	budget := 3000
	for {
		content := value
		content.Content, content.Truncated = truncateExcerpt(value.Content, budget)
		encoded, err := json.Marshal(content)
		if err != nil {
			return nil, err
		}
		result := &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{{URI: uri, MIMEType: "application/json", Text: string(encoded)}},
		}
		serialized, err := json.Marshal(result)
		if err != nil {
			return nil, err
		}
		if len(serialized) <= resourceResultLimit {
			return result, nil
		}
		if budget > 32 {
			budget /= 2
			continue
		}
		return nil, errors.New("documentation resource metadata exceeds the configured byte limit")
	}
}

func registerCuratedPrompts(server *mcp.Server, corpus *docscorpus.Corpus, identity docscorpus.BuildIdentity) {
	for _, question := range corpus.Questions() {
		question := question
		promptName := "jul-" + question.ID
		server.AddPrompt(&mcp.Prompt{
			Name: promptName, Title: question.Text,
			Description: "Start a documentation-grounded Jul question using the local curated corpus.",
		}, func(_ context.Context, _ *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			topics, err := corpus.SelectSources(question)
			if err != nil {
				return nil, err
			}
			missing := docscorpus.MissingCapabilities(question.Capabilities, identity.Capabilities)
			available := make([]docscorpus.Topic, 0, len(topics))
			for _, topic := range topics {
				missing = append(missing, docscorpus.MissingCapabilities(topic.Capabilities, identity.Capabilities)...)
				if docscorpus.TopicAllowed(topic, identity.Capabilities) {
					available = append(available, topic)
				}
			}
			missing = docscorpus.MissingCapabilities(missing, identity.Capabilities)
			result, err := boundedPromptResult(question, available, missing)
			if err != nil {
				return nil, err
			}
			return result, nil
		})
	}
}

func boundedPromptResult(question docscorpus.Question, topics []docscorpus.Topic, missing []string) (*mcp.GetPromptResult, error) {
	budget := 700
	for {
		var body strings.Builder
		body.WriteString("Answer this Jul documentation question using only the supplied excerpts. Cite the source path and section in your answer. If the excerpts do not answer it, say what is missing.\n\nQuestion: ")
		body.WriteString(question.Text)
		body.WriteString("\n")
		if len(missing) > 0 {
			body.WriteString("This local build does not include these required capabilities: ")
			body.WriteString(strings.Join(missing, ", "))
			body.WriteString(". Do not provide feature-specific instructions from memory.\n")
		}
		for _, topic := range topics {
			excerpt, truncated := truncateExcerpt(topic.Content, budget)
			body.WriteString("\n---\nSource: ")
			body.WriteString(topic.Source)
			body.WriteString("#")
			body.WriteString(topic.Anchor)
			body.WriteString("\nResource: jul://docs/topics/")
			body.WriteString(topic.ID)
			body.WriteString("\nExcerpt truncated: ")
			fmt.Fprint(&body, truncated)
			body.WriteString("\n")
			body.WriteString(excerpt)
			body.WriteString("\n")
		}
		result := &mcp.GetPromptResult{
			Description: "Curated, offline documentation context for " + question.ID + ".",
			Messages: []*mcp.PromptMessage{{
				Role: mcp.Role("user"), Content: &mcp.TextContent{Text: body.String()},
			}},
		}
		serialized, err := json.Marshal(result)
		if err != nil {
			return nil, err
		}
		if len(serialized) <= promptResultLimit {
			return result, nil
		}
		if budget > 32 {
			budget /= 2
			continue
		}
		return nil, errors.New("curated prompt metadata exceeds the configured byte limit")
	}
}

func addJSONResource(server *mcp.Server, uri, name, description string, read func(context.Context) (any, error)) {
	server.AddResource(&mcp.Resource{
		URI: uri, Name: name, Title: name, Description: description, MIMEType: "application/json",
	}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		value, err := read(ctx)
		if err != nil {
			return nil, err
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		result := &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "application/json", Text: string(encoded)}},
		}
		serialized, err := json.Marshal(result)
		if err != nil {
			return nil, err
		}
		if len(serialized) > resourceResultLimit {
			return nil, errors.New("resource result exceeds the configured byte limit")
		}
		return result, nil
	})
}

func registerTargetResources(server *mcp.Server, client *adminclient.Client, timeout time.Duration) {
	addJSONResource(server, "jul://target/status", "target-status", "Current safe status projection from the configured Jul target.", func(parent context.Context) (any, error) {
		ctx, cancel := context.WithTimeout(parent, timeout)
		defer cancel()
		status, _, err := client.Status(ctx)
		if err != nil {
			return nil, readError(err)
		}
		return statusProjection(status), nil
	})
	addJSONResource(server, "jul://target/capabilities", "target-capabilities", "Current capability projection from the configured Jul target.", func(parent context.Context) (any, error) {
		ctx, cancel := context.WithTimeout(parent, timeout)
		defer cancel()
		caps, _, err := client.Capabilities(ctx)
		if err != nil {
			return nil, readError(err)
		}
		return capabilitiesProjection(caps), nil
	})
}

func statusProjection(status adminapi.StatusResponse) statusResult {
	authority := status.ConfigAuthority
	if authority != "file_owned" && authority != "managed" {
		authority = "unknown"
	}
	return statusResult{
		Schema: "jul.mcp.status.v1", Ready: status.Ready, ConfigAuthority: authority,
		DriftDetected: status.Drift.Detected, PendingRestart: status.PendingRestart.Pending,
	}
}

func capabilitiesProjection(caps adminapi.CapabilitiesResponse) capabilitiesResult {
	return capabilitiesResult{
		Schema: "jul.mcp.capabilities.v1", ConfigSchemaVersion: caps.ConfigSchemaVersion,
		Build: caps.Build,
	}
}

func errorToolResult(message string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: message}}}
}
