// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"fmt"
	"io"
	"strings"

	"jul/internal/adminapi"
)

func renderLongLivedFinding(w io.Writer, d *adminapi.DiagnosisLongLived) {
	if d == nil {
		return
	}
	fmt.Fprintf(w, "Native evidence: %s (%s), activation %d\n", d.Owner, d.State, d.Activation)
	for _, s := range d.Installed {
		fmt.Fprintf(w, "  Installed: %s %s", s.Transport, s.Listen)
		if s.Withdrawn {
			fmt.Fprint(w, " withdrawn")
		}
		for _, item := range []struct{ key, value string }{
			{"route", s.RouteID}, {"pool", s.Pool}, {"scheme", s.PoolScheme}, {"match", s.Match},
		} {
			if item.value != "" {
				fmt.Fprintf(w, " %s=%s", item.key, item.value)
			}
		}
		if s.Occupancy != nil {
			fmt.Fprintf(w, " listener active=%d pending=%d cap=%d", s.Occupancy.Active, s.Occupancy.Pending, s.Occupancy.Cap)
		}
		if s.PoolState != nil {
			fmt.Fprintf(w, " pool members=%d active=%d pending=%d cap=%d", s.PoolState.Members, s.PoolState.Active, s.PoolState.Pending, s.PoolState.Cap)
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintf(w, "  Retention: terminal %ds, up to %d active and %d recent; omitted active=%d, ring wrapped=%t, scope limit reached=%t\n",
		d.WindowSeconds, d.ActiveCapacity, d.RecentCapacity, d.ActiveOmitted, d.RecentRingWrapped, d.ScopeLimitReached)
	for _, r := range d.Population {
		fmt.Fprintf(w, "  %s (count %d) listener=%s route=%s pool=%s scheme=%s\n",
			streamPopulationText(r), r.Count, r.Scope.Listen, r.Scope.RouteID, r.Scope.Pool, r.Scope.PoolScheme)
	}
	if r := d.Exact; r != nil {
		fmt.Fprintf(w, "  Exact %s: route=%s pool=%s listener=%s backend=%s\n", r.Reference, r.Scope.RouteID, r.Scope.Pool, r.Scope.Listen, r.Backend)
		fmt.Fprintf(w, "  %s; upstream headers=%t; input EOF=%t; timeout advertised=%t; started=%s; ended=%s\n",
			streamPopulationText(r.DiagnosisStreamPopulation), r.UpstreamHeaders, r.InputEOF, r.TimeoutAdvertised, r.StartedAt, r.EndedAt)
	}
}

func streamPopulationText(r adminapi.DiagnosisStreamPopulation) string {
	unit := "messages"
	switch r.Transport {
	case "tcp":
		unit = "bytes"
	case "udp":
		unit = "datagrams"
	}
	activation := "unknown"
	if r.Activation != 0 {
		activation = fmt.Sprint(r.Activation)
	}
	facts := []string{fmt.Sprintf("%s %s %s activation=%s", r.Transport, r.Freshness, r.Phase, activation), r.Stage}
	for _, v := range []string{r.Outcome, r.Reason, r.Selection, r.Status} {
		if v != "" {
			facts = append(facts, v)
		}
	}
	facts = append(facts, fmt.Sprintf("dispatch=%t; %s up=%d down=%d", r.Dispatched, unit, r.Up, r.Down))
	if r.Transport == "udp" {
		facts = append(facts, fmt.Sprintf("reuse=%d", r.Reused))
	}
	if r.DialAttempts != 0 {
		facts = append(facts, fmt.Sprintf("dial attempts=%d failures=%d", r.DialAttempts, r.DialFailures))
	}
	if r.LastDialFailure != "" {
		facts = append(facts, "last dial failure="+r.LastDialFailure)
	}
	if r.DecisionProvenance != "" {
		facts = append(facts, "pool decision provenance="+r.DecisionProvenance)
	}
	return strings.Join(facts, "; ")
}
