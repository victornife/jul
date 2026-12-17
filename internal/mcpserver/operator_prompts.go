// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build mcp

package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func registerOperatorPrompts(server *mcp.Server, connected, allowDiagnose bool) {
	server.AddPrompt(&mcp.Prompt{
		Name: "explain_feature", Title: "Explain a Jul feature",
		Description: "Explain a Jul feature using the local documentation catalog and citations.",
		Arguments:   []*mcp.PromptArgument{{Name: "feature", Description: "Feature or behavior to explain", Required: true}},
	}, func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		feature, err := requiredPromptArgument(req.Params.Arguments, "feature", 256)
		if err != nil {
			return nil, err
		}
		return operatorPrompt("Explain this Jul feature: " + strconv.Quote(feature) + ". Search the local documentation with search_docs, open the relevant jul://docs/{id} topic resources, and cite the source path and section. Distinguish built-in behavior from optional build capabilities. If the documentation does not support an answer, say what is missing instead of guessing.")
	})

	compatibilityContext := "Read jul://build to inspect the local MCP binary. No Jul target is connected, so do not claim that a remote target has compatible capabilities."
	if connected {
		compatibilityContext = "Read jul://build for the local MCP binary and jul://capabilities for the connected Jul target. Keep the two build identities distinct, then search the local documentation for the feature requirements."
	}
	server.AddPrompt(&mcp.Prompt{
		Name: "check_build_compatibility", Title: "Check Jul build compatibility",
		Description: "Compare local and connected Jul build capabilities against documented feature requirements.",
		Arguments:   []*mcp.PromptArgument{{Name: "feature", Description: "Feature or configuration whose build requirements to check", Required: true}},
	}, func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		feature, err := requiredPromptArgument(req.Params.Arguments, "feature", 256)
		if err != nil {
			return nil, err
		}
		return operatorPrompt(fmt.Sprintf("Check build compatibility for %s. %s Search with search_docs and cite the source topic. Report missing capabilities explicitly; do not infer that the local MCP build and target build are identical.", strconv.Quote(feature), compatibilityContext))
	})

	if !connected || !allowDiagnose {
		return
	}

	server.AddPrompt(&mcp.Prompt{
		Name: "diagnose_failing_route", Title: "Diagnose a failing route",
		Description: "Use the opted-in native Diagnose tool for an existing request.",
		Arguments: []*mcp.PromptArgument{
			{Name: "host", Description: "Request Host, optionally including the port", Required: true},
			{Name: "path", Description: "Request path without query or fragment", Required: true},
			{Name: "request_id", Description: "Existing request reference from the access-log tail", Required: true},
			{Name: "method", Description: "Request method; defaults to GET"},
			{Name: "scheme", Description: "Request scheme: http or https"},
			{Name: "listen", Description: "Serving listener address when multiple listeners accept the host"},
		},
	}, func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		host, err := requiredPromptArgument(req.Params.Arguments, "host", 261)
		if err != nil {
			return nil, err
		}
		path, err := requiredPromptArgument(req.Params.Arguments, "path", 2048)
		if err != nil {
			return nil, err
		}
		requestID, err := requiredPromptArgument(req.Params.Arguments, "request_id", 128)
		if err != nil {
			return nil, err
		}
		input, err := diagnosisPromptInput("route", req.Params.Arguments, map[string]string{
			"host": host, "path": path, "request_id": requestID,
		})
		if err != nil {
			return nil, err
		}
		return operatorPrompt(fmt.Sprintf("Diagnose the existing route request by calling diagnose_request with this input: %s. Explain only the returned categorical finding, cite any relevant documentation, and state clearly if evidence is denied or unavailable.", input))
	})

	server.AddPrompt(&mcp.Prompt{
		Name: "diagnose_cache_outcome", Title: "Diagnose a cache outcome",
		Description: "Use the opted-in native Diagnose tool to explain a cache decision.",
		Arguments: []*mcp.PromptArgument{
			{Name: "host", Description: "Request Host, optionally including the port", Required: true},
			{Name: "path", Description: "Request path without query or fragment", Required: true},
			{Name: "method", Description: "Request method; defaults to GET"},
			{Name: "scheme", Description: "Request scheme: http or https"},
			{Name: "listen", Description: "Serving listener address when multiple listeners accept the host"},
		},
	}, func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		host, err := requiredPromptArgument(req.Params.Arguments, "host", 261)
		if err != nil {
			return nil, err
		}
		path, err := requiredPromptArgument(req.Params.Arguments, "path", 2048)
		if err != nil {
			return nil, err
		}
		input, err := diagnosisPromptInput("cache", req.Params.Arguments, map[string]string{
			"host": host, "path": path,
		})
		if err != nil {
			return nil, err
		}
		return operatorPrompt(fmt.Sprintf("Diagnose the cache decision by calling diagnose_request with this input: %s. Explain only the returned categorical finding, cite relevant documentation, and state clearly if evidence is denied or unavailable.", input))
	})
}

func diagnosisPromptInput(question string, supplied, required map[string]string) (string, error) {
	input := make(map[string]string, len(required)+4)
	input["question"] = question
	for name, value := range required {
		input[name] = value
	}
	for _, name := range []string{"method", "scheme", "listen"} {
		value := strings.TrimSpace(supplied[name])
		if value == "" {
			continue
		}
		maxBytes := map[string]int{"method": 16, "scheme": 5, "listen": 261}[name]
		if len(value) > maxBytes {
			return "", fmt.Errorf("prompt argument %q exceeds its byte limit", name)
		}
		if name == "scheme" && value != "http" && value != "https" {
			return "", errors.New("prompt argument \"scheme\" must be http or https")
		}
		input[name] = value
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func requiredPromptArgument(arguments map[string]string, name string, maxBytes int) (string, error) {
	value := strings.TrimSpace(arguments[name])
	if value == "" {
		return "", fmt.Errorf("prompt argument %q is required", name)
	}
	if len(value) > maxBytes {
		return "", fmt.Errorf("prompt argument %q exceeds its byte limit", name)
	}
	return value, nil
}

func operatorPrompt(text string) (*mcp.GetPromptResult, error) {
	result := &mcp.GetPromptResult{
		Description: "A Jul operator workflow using the MCP server catalog.",
		Messages: []*mcp.PromptMessage{{
			Role: mcp.Role("user"), Content: &mcp.TextContent{Text: text},
		}},
	}
	serialized, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	if len(serialized) > promptResultLimit {
		return nil, errors.New("operator prompt exceeds the configured byte limit")
	}
	return result, nil
}
