// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"fmt"
	"io"
	"strings"

	"jul/internal/adminapi"
)

func renderHTTP3Finding(w io.Writer, d *adminapi.DiagnosisHTTP3) {
	if d == nil {
		return
	}
	fmt.Fprintf(w, "HTTP/3 compiled: %t; activation %d\n", d.Compiled, d.ActivationID)
	if d.Listener == nil {
		if len(d.Listeners) != 0 {
			fmt.Fprintf(w, "Bound listeners: %s\n", strings.Join(d.Listeners, ", "))
		}
		if d.MoreListeners {
			fmt.Fprintln(w, "Only the first 32 matching listeners are listed. Use --listen to inspect a known address.")
		}
		return
	}
	v := d.Listener
	fmt.Fprintf(w, "Listener %s: TLS %t, HTTP/3 configured %t; QUIC %s; Alt-Svc %s\n",
		v.Listen, v.TLS, v.Configured, v.QUICState, v.AltSvc)
	if v.Failure != "" {
		fmt.Fprintf(w, "  Local QUIC failure: %s at %s\n", v.Failure, v.FailedAt)
	}
	if v.CertificateVerdict != "" {
		fmt.Fprintf(w, "  Installed certificate verdict: %s\n", v.CertificateVerdict)
	}
	fmt.Fprintf(w, "  Local protocol observations (%ds): TCP %s; HTTP/3 %s\n",
		v.WindowSeconds, v.TCPObservation, v.HTTP3Observation)
	for _, sample := range v.Observations {
		fmt.Fprintf(w, "    %s: %s, activation %d (%s)",
			sample.Time, sample.Protocol, sample.ActivationID, sample.State)
		if sample.ConnectionActivation != 0 {
			fmt.Fprintf(w, "; QUIC connection activation %d", sample.ConnectionActivation)
		}
		fmt.Fprintln(w)
	}
}
