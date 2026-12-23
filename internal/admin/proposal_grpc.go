// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"encoding/hex"
	"net/http"
	"strings"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/server"
)

const grpcMappingOperation = "route_set_grpc_unary_mapping"

func proposalRPC(rpc string) bool {
	if !proposalText(rpc, 256) {
		return false
	}
	service, method, ok := strings.Cut(rpc, ".")
	if !ok || service == "" || method == "" {
		return false
	}
	for part := range strings.SplitSeq(rpc, ".") {
		if part == "" || strings.ContainsRune("0123456789", rune(part[0])) ||
			strings.Trim(part, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_") != "" {
			return false
		}
	}
	return true
}

func grpcMappingEvidence(f adminapi.Diagnosis) *adminapi.DiagnosisEvidence {
	var match *adminapi.DiagnosisEvidence
	for i := range f.Evidence {
		ev := &f.Evidence[i]
		if ev.Fact != "grpc_outcome" {
			continue
		}
		if match != nil || ev.GRPC == nil || ev.Type != "observed" || ev.Source != "access_log.tail" ||
			ev.RouteID == "" || ev.Generation != f.Target.Generation || ev.RequestID != f.Scope.RequestID {
			return nil
		}
		match = ev
	}
	if match == nil || f.Code != "grpc.application_status" || f.Conclusion != adminapi.ConclusionObserved {
		return nil
	}
	g := match.GRPC
	if g.Mode != "transcoded" || g.Outcome != "application_status" || !proposalRPC(g.RPC) ||
		!proposalText(g.Backend, 261) || g.Status == "" || !proposalText(g.Descriptor, 64) {
		return nil
	}
	if raw, err := hex.DecodeString(g.Descriptor); err != nil || len(raw) != 32 || strings.ToLower(g.Descriptor) != g.Descriptor {
		return nil
	}
	return match
}

func (s *Server) deriveGRPCMappingProposal(source *config.Config, live server.LiveSnapshot, f adminapi.Diagnosis, intent adminapi.ProposalIntent) (proposalRecipe, *adminapi.Error) {
	ev := grpcMappingEvidence(f)
	if ev == nil || ev.GRPC.RPC == intent.RPC {
		return proposalIneligible("Qualifying evidence must identify a different RPC selected by a completed transcoded exchange.")
	}
	op, ok := proposalRouteOperation(source, ev.RouteID)
	sim, _ := s.simulateServing(live, f.Scope)
	if !ok || sim.Selected == nil || sim.Selected.Action != "grpc_transcode" || sim.Location == nil ||
		routeID(sim.Location) != ev.RouteID || len(sim.Location.Rewrites) != 0 ||
		live.GRPCDescriptorMatches == nil || !live.GRPCDescriptorMatches(ev.RouteID, ev.GRPC.Descriptor) {
		return proposalIneligible("The exchange must bind to a unique serving route and its installed descriptor, without request rewrites.")
	}
	i, j, _ := proposalRouteIndex(source, ev.RouteID)
	transcode := source.Servers[i].Locations[j].GRPCTranscode
	if transcode == nil || transcode.DescriptorSet == "" || transcode.UseReflection || transcode.UnaryMapping != nil {
		return proposalIneligible("Only a file-backed descriptor with no existing override can be reviewed.")
	}
	op.Op = grpcMappingOperation
	op.UnaryMapping = &adminapi.ProposalUnaryMapping{
		DescriptorSHA256: ev.GRPC.Descriptor, Method: f.Scope.Method, Path: f.Scope.Path,
		FromRPC: ev.GRPC.RPC, ToRPC: intent.RPC,
	}
	return proposalRecipe{
		op: op, edit: adminapi.ProposalEdit{Resource: ev.RouteID, Field: "grpc_transcode.unary_mapping", Before: ev.GRPC.RPC, After: intent.RPC},
		consumer: []adminapi.ProposalRouteConsumer{{RouteID: ev.RouteID, Listen: op.Listen, ServerNames: op.ServerNames, Match: op.MatchType, Path: op.Path}},
		verify:   "After separate native publication, confirm the selected RPC and expected application response with a fresh request ID. Independently verify the unchanged control binding.",
	}, nil
}

func (s *Server) checkGRPCMapping(ctx context.Context, r *http.Request, live server.LiveSnapshot, recipe proposalRecipe) *adminapi.Error {
	i, j, ok := proposalRouteIndex(live.EffectiveConfig, recipe.edit.Resource)
	if !ok || recipe.op.UnaryMapping == nil {
		return proposalStale("The serving mapping lacks a bound native selector.")
	}
	tc := live.EffectiveConfig.Servers[i].Locations[j].GRPCTranscode
	if tc == nil || tc.UseReflection || tc.UnaryMapping != nil {
		return proposalStale("The serving mapping is no longer eligible.")
	}
	mapping := config.GRPCUnaryMapping(*recipe.op.UnaryMapping)
	ready := startDiagnosisWorker(s, r, func() error {
		return validateGRPCMapping(ctx, tc.DescriptorSet, mapping)
	})
	if ready == nil {
		return adminapi.Errorf(adminapi.CodeRateLimited, "Another evidence read is still in progress.")
	}
	select {
	case err := <-ready:
		if ctx.Err() != nil {
			return adminapi.Errorf(adminapi.CodeOperationTimeout, "Descriptor revalidation did not complete within the proposal budget.")
		}
		if err != nil {
			return proposalStale("The descriptor changed or cannot prove one compatible literal unary binding.")
		}
		return nil
	case <-ctx.Done():
		return adminapi.Errorf(adminapi.CodeOperationTimeout, "Descriptor revalidation did not complete within the proposal budget.")
	}
}

func proposalOnlyGRPCMapping(before, after *config.Config, id string, op *adminapi.ProposalUnaryMapping) bool {
	i, j, ok := proposalRouteIndex(before, id)
	if !ok || op == nil || after == nil {
		return false
	}
	expected := proposalRouteCopy(before, i)
	location := &expected.Servers[i].Locations[j]
	if location.GRPCTranscode == nil || location.GRPCTranscode.UnaryMapping != nil {
		return false
	}
	tc := *location.GRPCTranscode
	mapping := config.GRPCUnaryMapping(*op)
	tc.UnaryMapping = &mapping
	location.GRPCTranscode = &tc
	return proposalConfigEqual(&expected, after)
}
