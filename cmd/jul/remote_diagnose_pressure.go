// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"fmt"
	"io"
	"strconv"

	"jul/internal/adminapi"
)

func renderPressureAdmission(w io.Writer, d adminapi.Diagnosis) {
	fact := func(value *uint64) string {
		if value == nil {
			return "unavailable"
		}
		return strconv.FormatUint(*value, 10)
	}
	if p := d.Pressure; p != nil {
		if s := p.Process; s != nil {
			fmt.Fprintf(w, "Process (%s at %s): RSS %s bytes; no RSS denominator\n", s.Source, s.SampledAt, fact(s.RSSBytes))
			fmt.Fprintf(w, "  %s: open %s, limit %s (%s), headroom %s, %s\n",
				s.DescriptorKind, fact(s.OpenDescriptors), fact(s.DescriptorLimit), s.DescriptorLimitSource,
				fact(s.DescriptorHeadroom), s.DescriptorState)
		} else {
			fmt.Fprintln(w, "Process capacity unavailable")
		}
		if i := p.Inspection; i != nil {
			fmt.Fprintf(w, "Inspection (%s at %s, %s v%d): %d/%d accounted bytes; evaluations %d/%d + %d waiting\n",
				i.Source, i.SampledAt, i.Mode, i.LimitsVersion, i.UsedBytes, i.MaxBytes,
				i.ActiveEvaluations, i.MaxEvaluations, i.QueuedEvaluations)
			for _, event := range i.Decisions {
				fmt.Fprintf(w, "  %s since boot: %d refused, %d would refuse\n", event.Reason, event.Refused, event.WouldRefuse)
			}
		} else {
			fmt.Fprintln(w, "Inspection evidence unavailable")
		}
	}
	if a := d.Admission; a != nil {
		fmt.Fprintf(w, "Listener %s (activation %d)\n", d.Scope.Listen, a.ActivationID)
		for _, gate := range a.Transports {
			fmt.Fprintf(w, "  %s (%s): %s\n", gate.Transport, gate.Source, gate.State)
			if q := gate.Queue; q != nil {
				fmt.Fprintf(w, "    At %s: %d active, %d waiting, cap %d (0 = unlimited)\n", q.SampledAt, q.Active, q.Waiting, q.Limit)
				fmt.Fprintf(w, "    %d queued since %s (not refusals)\n", q.Queued, q.WindowStart)
			}
		}
	}
}
