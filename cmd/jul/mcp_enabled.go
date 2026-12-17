// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build mcp

package main

import (
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"jul/internal/adminclient"
	"jul/internal/mcpserver"
)

type mcpTokenInput struct{}

func (mcpTokenInput) Read([]byte) (int, error) {
	return 0, errors.New("MCP reserves stdin for protocol messages; use a token file")
}

func cmdMCP(args []string) int {
	return runMCP(args, &mcp.StdioTransport{MaxLineLength: 64 << 10})
}

func runMCP(args []string, transport mcp.Transport) int {
	fs, common, allowDiagnose, docsOnly := newMCPFlagSet()
	if code, ok := parseCommandFlags(fs, "mcp", args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		return renderUsageError(false, "mcp", "unexpected positional arguments")
	}
	if *docsOnly {
		var explicit []string
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "endpoint", "profile", "token-file", "ca-file", "client-cert", "client-key", "timeout", "allow-diagnose":
				explicit = append(explicit, "--"+f.Name)
			}
		})
		if len(explicit) > 0 {
			return renderUsageError(false, "mcp", "--docs-only cannot be combined with "+strings.Join(explicit, ", "))
		}
		server, err := mcpserver.NewDocsOnly()
		if err != nil {
			fmt.Fprintln(stderr, "jul mcp: could not initialize local documentation")
			return 1
		}
		return runMCPServer(server, transport)
	}
	if (strings.TrimSpace(common.endpoint) == "") == (strings.TrimSpace(common.profile) == "") {
		return renderUsageError(false, "mcp", "provide exactly one of --endpoint and --profile")
	}

	// Bind the target and credentials at process start. Ambient JUL_* settings
	// are not part of this delegation, even when the host inherited them.
	opts := common.connectionOptions(mcpTokenInput{})
	opts.Getenv = func(string) string { return "" }
	cfg, warnings, err := adminclient.ResolveConnection(opts)
	if err != nil {
		return renderRemoteError(false, "mcp", err, "")
	}
	if cfg.Token == "" && cfg.ClientCertFile == "" {
		return renderUsageError(false, "mcp", "configure an explicit bearer token file or mTLS client certificate")
	}
	client, err := adminclient.New(cfg)
	if err != nil {
		return renderRemoteError(false, "mcp", err, "")
	}
	for _, warning := range warnings {
		fmt.Fprintln(stderr, warning)
	}

	server, err := mcpserver.New(client, cfg.Timeout, *allowDiagnose)
	if err != nil {
		fmt.Fprintln(stderr, "jul mcp: could not initialize local documentation")
		return 1
	}
	return runMCPServer(server, transport)
}

func runMCPServer(server *mcp.Server, transport mcp.Transport) int {
	ctx, cancel := remoteContext()
	defer cancel()
	if err := server.Run(ctx, transport); err != nil && ctx.Err() == nil {
		// The transport error may contain peer-controlled frame data.
		fmt.Fprintln(stderr, "jul mcp: protocol connection failed")
		return 1
	}
	return 0
}
