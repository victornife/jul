// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build mcp

// Package mcpserver adapts bounded native operations to the MCP tool protocol.
package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"jul/internal/adminapi"
	"jul/internal/adminclient"
	"jul/internal/buildcaps"
)

type statusResult struct {
	Schema          string `json:"schema"`
	Ready           bool   `json:"ready"`
	ConfigAuthority string `json:"config_authority"`
	DriftDetected   bool   `json:"drift_detected"`
	PendingRestart  bool   `json:"pending_restart"`
}

type capabilitiesResult struct {
	Schema              string          `json:"schema"`
	ConfigSchemaVersion int             `json:"config_schema_version"`
	Build               buildcaps.Flags `json:"build"`
}

type diagnoseInput struct {
	Host      string `json:"host"`
	Path      string `json:"path"`
	Method    string `json:"method,omitempty"`
	Scheme    string `json:"scheme,omitempty"`
	Listen    string `json:"listen,omitempty"`
	Question  string `json:"question,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

const diagnoseSchema = `{
	"type": "object",
	"additionalProperties": false,
	"required": ["host", "path"],
	"properties": {
		"host": {"type": "string", "maxLength": 261, "pattern": "^[^/ \\t\\r\\n]+$", "description": "Request Host, optionally including the port"},
		"path": {"type": "string", "maxLength": 2048, "pattern": "^/[^?# \\t\\r\\n]*$", "description": "Request path without a query string or fragment"},
		"method": {"type": "string", "maxLength": 16, "pattern": "^[A-Za-z]*$", "description": "Request method, defaults to GET"},
		"scheme": {"type": "string", "enum": ["http", "https"]},
		"listen": {"type": "string", "maxLength": 261, "description": "Serving listener address when multiple listeners accept the host"},
		"question": {"type": "string", "enum": ["route", "cache"], "description": "Defaults to route"},
		"request_id": {"type": "string", "maxLength": 128, "pattern": "^[A-Za-z0-9!#$%&'*+.^_|~\\x60-]*$", "description": "Existing request reference, required for route diagnosis"}
	}
}`

// New registers a fixed read-only catalog on one configured native client.
func New(client *adminclient.Client, timeout time.Duration, allowDiagnose bool) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "jul", Version: "1.0.0"}, nil)

	emptyInput := json.RawMessage(`{"type":"object","additionalProperties":false}`)
	mcp.AddTool(server, readTool("get_status", "Read readiness, configuration authority, drift and pending restart for the configured Jul target.", emptyInput),
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, statusResult, error) {
			status, _, err := client.Status(ctx)
			if err != nil {
				return nil, statusResult{}, readError(err)
			}
			authority := status.ConfigAuthority
			if authority != "file_owned" && authority != "managed" {
				authority = "unknown"
			}
			return nil, statusResult{
				Schema: "jul.mcp.status.v1", Ready: status.Ready, ConfigAuthority: authority,
				DriftDetected: status.Drift.Detected, PendingRestart: status.PendingRestart.Pending,
			}, nil
		})
	mcp.AddTool(server, readTool("get_capabilities", "Read compiled feature flags and the configuration schema version on the configured Jul target.", emptyInput),
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, capabilitiesResult, error) {
			caps, _, err := client.Capabilities(ctx)
			if err != nil {
				return nil, capabilitiesResult{}, readError(err)
			}
			return nil, capabilitiesResult{
				Schema: "jul.mcp.capabilities.v1", ConfigSchemaVersion: caps.ConfigSchemaVersion, Build: caps.Build,
			}, nil
		})
	if allowDiagnose {
		mcp.AddTool(server, readTool("diagnose_request", "Explain a route or cache outcome using the native read-only Diagnose API. Returns only bounded finding categories. Use scope values already approved for this MCP host.", json.RawMessage(diagnoseSchema)),
			func(ctx context.Context, _ *mcp.CallToolRequest, input diagnoseInput) (*mcp.CallToolResult, adminapi.FindingProjection, error) {
				ctx, cancel := context.WithTimeout(ctx, timeout)
				defer cancel()
				finding, err := diagnose(ctx, client, input)
				return nil, finding, err
			})
	}
	return server
}

func readTool(name, description string, schema json.RawMessage) *mcp.Tool {
	return &mcp.Tool{
		Name: name, Description: description, InputSchema: schema,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}
}

func diagnose(ctx context.Context, client *adminclient.Client, input diagnoseInput) (adminapi.FindingProjection, error) {
	// JSON Schema counts characters; native Diagnose limits these fields in bytes.
	if len(input.Host) > 261 || len(input.Path) > 2048 || len(input.Listen) > 261 {
		return adminapi.FindingProjection{}, errors.New("host, path or listen exceeds its byte limit")
	}
	if input.Question != adminapi.DiagnosisQuestionCache && input.RequestID == "" {
		return adminapi.FindingProjection{}, errors.New("route diagnosis requires an existing request ID")
	}
	status, _, err := client.Status(ctx)
	if err != nil {
		return adminapi.FindingProjection{}, readError(err)
	}
	if status.ServingVersion == "" || status.BootID == "" {
		return adminapi.FindingProjection{}, errors.New("could not verify the Jul serving target")
	}

	finding, _, err := client.Diagnose(ctx, adminapi.DiagnoseRequest{
		Question: input.Question, Method: input.Method, Scheme: input.Scheme,
		Host: input.Host, Path: input.Path, Listen: input.Listen, RequestID: input.RequestID,
		Target: &adminapi.DiagnosisTarget{ServingVersion: status.ServingVersion, BootID: status.BootID},
	})
	if err != nil {
		return adminapi.FindingProjection{}, readError(err)
	}
	if finding.Code == adminapi.DiagnosisPermissionDenied {
		return adminapi.FindingProjection{}, errors.New("access to the requested evidence was denied")
	}
	if finding.Code == adminapi.DiagnosisTargetMismatch || finding.Target.Kind != "serving" ||
		finding.Target.ServingVersion != status.ServingVersion || finding.Target.BootID != status.BootID {
		return adminapi.FindingProjection{}, errors.New("the Jul serving target changed during diagnosis")
	}
	projected, err := adminapi.ProjectDiagnosis(finding)
	if err != nil {
		return adminapi.FindingProjection{}, errors.New("the Jul finding is stale or unsupported")
	}
	return projected, nil
}

// Native error messages may include deployment details. Only closed messages
// are suitable for the MCP result.
func readError(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return errors.New("read from Jul was canceled")
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("read from Jul timed out")
	}
	var apiError *adminclient.APIError
	if errors.As(err, &apiError) {
		switch apiError.Status {
		case http.StatusUnauthorized:
			return errors.New("authentication required by Jul")
		case http.StatusForbidden:
			return errors.New("access to this Jul operation was denied")
		case http.StatusBadRequest, http.StatusUnprocessableEntity:
			return errors.New("input was refused by Jul")
		case http.StatusTooManyRequests:
			return errors.New("read limit reached in Jul")
		}
	}
	return errors.New("could not complete the read from Jul")
}
