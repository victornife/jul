// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build !mcp

package admin

import "context"

func (*Server) mcpCacheAccess(context.Context) (allowed, isMCP bool) { return false, false }
