// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
)

// NativeGRPCRouteID labels gRPC diagnostics without assigning a new durable
// config selector. Without route_id the label changes when the match changes.
func NativeGRPCRouteID(srv ServerConfig, loc LocationConfig) string {
	if loc.RouteID != nil && *loc.RouteID != "" {
		return *loc.RouteID
	}
	hosts := slices.Clone(srv.ServerNames)
	slices.Sort(hosts)
	raw, _ := json.Marshal([]any{srv.Listen, hosts, loc.Match})
	sum := sha256.Sum256(raw)
	return "g-" + hex.EncodeToString(sum[:16])
}
