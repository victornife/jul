// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"slices"
	"strings"
	"testing"

	"jul/internal/config"
)

func TestAgentTrafficConfigProjectionAndDiff(t *testing.T) {
	id := "r-example"
	start := config.ProxyTarget("127.0.0.1:9001", "127.0.0.1:8080")
	start.Servers[0].Locations[0].RouteID = &id
	next, err := start.Clone()
	if err != nil {
		t.Fatal(err)
	}
	next.Servers[0].Locations[0].AgentTraffic = "observed"
	next.AgentTraffic = map[string]config.AgentTrafficPolicy{
		"observed":         {},
		"enforced":         {Mode: "enforce"},
		"${env:REDACT_ME}": {},
	}
	traffic := projectIssue81TrafficControls(next).AgentTraffic
	if len(traffic) != 2 || traffic[0].Name != "enforced" || traffic[0].Mode != "enforce" ||
		traffic[1].Mode != "observe" || traffic[1].Routes != 1 || traffic[1].Attachments[0].RouteID != id ||
		traffic[1].Attachments[0].Listen != "127.0.0.1:8080" {
		t.Fatalf("unexpected agent traffic projection: %+v", traffic)
	}
	diff := DiffConfigs(start, next)
	if !slices.ContainsFunc(diff.Modifications, func(entry DiffEntry) bool {
		return entry.Kind == "agent_traffic" && strings.Contains(entry.Detail, "attachment")
	}) || !slices.ContainsFunc(diff.Warnings, func(warning string) bool { return strings.Contains(warning, "removed signer") }) {
		t.Fatalf("agent trust and route transition need actionable preview evidence: %+v", diff)
	}
}
