// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import "flag"

func newMCPFlagSet() (*flag.FlagSet, *remoteCommon, *bool, *bool) {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	common := &remoteCommon{}
	common.bindConnection(fs, 0)
	fs.Lookup("endpoint").Usage = "remote Jul admin endpoint"
	fs.Lookup("token-file").Usage = "bearer token file; stdin is reserved for MCP"
	fs.Lookup("timeout").Usage = "HTTP read timeout (defaults to the profile timeout or the standard timeout)"
	allowDiagnose := fs.Bool("allow-diagnose", false, "let the MCP host request bounded route and cache findings")
	docsOnly := fs.Bool("docs-only", false, "serve local documentation without connecting to a Jul target")
	return fs, common, allowDiagnose, docsOnly
}
