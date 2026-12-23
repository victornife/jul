// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package diagnose

import (
	"fmt"

	"jul/internal/adminapi"
)

func grpcFinding(d *adminapi.Diagnosis, in Input, sel *adminapi.DiagnosisSelection, rec *Record) {
	const docs = "docs/grpc-transcoding.md"
	d.Code = "grpc.no_evidence"
	d.Summary = "No current request record establishes a gRPC outcome for the selected route."
	d.NextCheck = next("Confirm the serving route and send a fresh request with a unique request ID.", statusCheck(), logsCheck())
	d.NextCheck.Docs = docs
	if rec == nil || in.TargetChanged || rec.Generation == 0 || rec.Generation != in.Target.Generation ||
		sel.RouteID == "" || sel.RouteID != rec.RouteID ||
		rec.Listen != in.Simulation.ServingListen || rec.TLS != (in.Simulation.Scheme == "https") ||
		((sel.Action != "grpc" || rec.GRPC.Mode != "native") &&
			(sel.Action != "grpc_transcode" || rec.GRPC.Mode != "transcoded")) {
		return
	}
	g := rec.GRPC
	switch g.Outcome {
	case "mapping_rejected":
		d.Summary = "The transcoder rejected the request before dispatching an RPC."
	case "transport_failure":
		d.Summary = "The upstream gRPC transport failed without an attributable application status."
	case "unattributed":
		d.Summary = "The gRPC call failed without evidence that its status came from the backend application."
	case "application_status":
		if g.Status == "" || g.Backend == "" {
			return
		}
		d.Summary = fmt.Sprintf("The responding gRPC backend returned application status %s.", g.Status)
	case "no_eligible_backend":
		d.Summary = "No eligible gRPC backend was available to attempt the call."
	default:
		return
	}
	d.Code = "grpc." + g.Outcome
	d.Conclusion = adminapi.ConclusionObserved
	d.Freshness.State = "current"
	d.Evidence = append(d.Evidence, adminapi.DiagnosisEvidence{
		Type: "observed", Source: "access_log.tail", Fact: "grpc_outcome",
		Generation: rec.Generation, RouteID: rec.RouteID, RequestID: in.Scope.RequestID,
		Time: adminapi.Timestamp(rec.Time),
		GRPC: &adminapi.DiagnosisGRPCOutcome{
			Mode: g.Mode, Outcome: g.Outcome, RPC: g.RPC, Descriptor: g.Descriptor,
			Status: g.Status, Backend: g.Backend,
		},
	})
}
