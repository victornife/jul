// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"fmt"
	"io"

	"jul/internal/adminapi"
)

func renderDiscoveryFinding(w io.Writer, d adminapi.Diagnosis) {
	f := d.Discovery
	if f == nil {
		return
	}
	fmt.Fprintf(w, "Serving pool: %s (%s); %s at %s, activation %d\n", d.Scope.Pool, d.Scope.PoolScheme, f.Source, f.SampledAt, f.ActivationID)
	fmt.Fprintf(w, "  Provider %s; Consul compiled %t; Kubernetes compiled %t\n", emptyDash(f.Provider), f.ConsulCompiled, f.KubeCompiled)
	if f.Worker != 0 {
		fmt.Fprintf(w, "  Worker %d; egress generation %d; refresh in flight: %t; last result %s at %s\n",
			f.Worker, f.EgressGeneration, f.Refreshing, emptyDash(f.LatestOutcome), emptyDash(f.LatestFinishedAt))
	}
	if f.AcceptedAgeMS != nil && f.AcceptedChanged != nil {
		fmt.Fprintf(w, "  Last accepted: %s (%d ms ago); membership changed: %t\n", f.AcceptedAt, *f.AcceptedAgeMS, *f.AcceptedChanged)
	}
	if f.RecoveredAt != "" {
		fmt.Fprintf(w, "  Recovered at %s\n", f.RecoveredAt)
	}
	if m := f.Membership; m != nil {
		fmt.Fprintf(w, "  Members: %d (%s); retained: %t\n", m.Total, m.Source, m.Retained)
		if m.EmptyInstalledAt != "" {
			fmt.Fprintf(w, "  Authoritative empty membership installed at %s\n", m.EmptyInstalledAt)
		}
		if m.OrdinaryEligible != nil && m.ProbeEligible != nil {
			fmt.Fprintf(w, "  Eligible: %d ordinary, %d recovery probe\n", *m.OrdinaryEligible, *m.ProbeEligible)
		} else if m.Eligible != nil {
			fmt.Fprintf(w, "  Eligible: %d\n", *m.Eligible)
		} else {
			fmt.Fprintln(w, "  Full eligibility unavailable (sample truncated)")
		}
		for i, s := range m.Sampled {
			fmt.Fprintf(w, "    Sample %d: active %s; circuit %s; at capacity %t; eligible %t\n",
				i+1, s.Active, s.Circuit, s.AtCapacity, s.Eligible)
		}
	}
}
