// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build grpc

package admin

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/server"
	"jul/internal/transcode"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

func TestSelectiveGRPCMappingReview(t *testing.T) {
	descriptorFixture, err := os.ReadFile("../../testdata/grpc/api.pb")
	if err != nil {
		t.Fatal(err)
	}
	var set descriptorpb.FileDescriptorSet
	if err := proto.Unmarshal(descriptorFixture, &set); err != nil {
		t.Fatal(err)
	}
	svc := set.File[0].Service[0]
	replacement := proto.Clone(svc.Method[0]).(*descriptorpb.MethodDescriptorProto)
	replacement.Name, replacement.Options = proto.String("Replacement"), nil
	svc.Method = append(svc.Method, replacement)
	raw, err := (proto.MarshalOptions{Deterministic: true}).Marshal(&set)
	if err != nil {
		t.Fatal(err)
	}
	const before, after, route = "echo.EchoService.Echo", "echo.EchoService.Replacement", "grpc-test-route"
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	descriptor := filepath.Join(t.TempDir(), "api.pb")
	if err := os.WriteFile(descriptor, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	want := config.GRPCUnaryMapping{DescriptorSHA256: digest, Method: http.MethodPost, Path: "/v1/echo", FromRPC: before, ToRPC: after}
	if err := transcode.ValidatePinnedUnaryMapping(t.Context(), descriptor, want); err != nil {
		t.Fatal(err)
	}
	for _, authority := range []string{"managed", "file_owned"} {
		t.Run(authority, func(t *testing.T) {
			f := newDiagnoseFixture()
			loc := &f.cfg.Servers[0].Locations[2]
			loc.RouteID, loc.ProxyPass, loc.Match.Path = new(route), "", want.Path
			loc.GRPCTranscode = &config.GRPCTranscodeConfig{Target: diagPortalAddr, DescriptorSet: descriptor}
			cfg, err := config.Marshal(f.cfg)
			if err != nil {
				t.Fatal(err)
			}
			f.cfg, err = config.Parse(cfg)
			if err != nil {
				t.Fatal(err)
			}
			f.record("review-grpc", http.StatusOK, "")
			log := &f.logs[0]
			log.Method, log.Path, log.RouteID, log.Generation, log.ServingListener = want.Method, want.Path, route, 1, f.cfg.Servers[0].Listen
			log.GRPC = middleware.GRPCRequestOutcome{
				Mode: "transcoded", Outcome: "application_status", RPC: before, Descriptor: digest,
				Backend: diagPortalAddr, Status: "OK",
			}
			deps := f.deps()
			snapshot := deps.LiveSnapshot
			deps.LiveSnapshot = func() server.LiveSnapshot {
				live := snapshot()
				live.GRPCDescriptorMatches = func(id, hash string) bool { return id == route && hash == digest }
				return live
			}
			deps.ReadConfigRaw = func() ([]byte, error) { return slices.Clone(cfg), nil }
			deps.Authority = func() ConfigAuthorityStatus { return ConfigAuthorityStatus{Mode: authority, Source: "explicit"} }
			s := newTestServer(t, config.AdminConfig{}, deps)
			code, finding, reply := diagnoseRequest(t, s, `{"question":"grpc","method":"POST","host":"127.0.0.1:18081","path":"/v1/echo","request_id":"review-grpc"}`, t.Context())
			if code != http.StatusOK || finding.Code != "grpc.application_status" {
				t.Fatalf("gRPC fixture: %d %s", code, reply)
			}
			req := adminapi.RouteCorrectionProposalRequest{
				Action: adminapi.RouteCorrectionProposalReview, Finding: finding,
				Selective: &adminapi.SelectiveProposal{Recipe: adminapi.ProposalGRPCUnaryMapping,
					Intent: adminapi.ProposalIntent{OwnerReference: "rpc-owner", RPC: after}},
			}
			for _, rpc := range []string{"", "Echo", "echo..Echo", "echo.0Echo"} {
				t.Run("invalid operator RPC "+rpc, func(t *testing.T) {
					bad := req
					selective := *req.Selective
					selective.Intent.RPC = rpc
					bad.Selective = &selective
					got := postV1JSON(t, s, "/api/v1/diagnose/proposal", "", "", bad)
					if got.Code != http.StatusBadRequest {
						t.Fatalf("invalid RPC accepted: %d %s", got.Code, got.Body)
					}
				})
			}
			for _, tc := range []struct {
				name   string
				change func(*config.Config, *server.LiveSnapshot, *adminapi.Diagnosis)
			}{
				{"missing application attribution", func(_ *config.Config, _ *server.LiveSnapshot, f *adminapi.Diagnosis) {
					f.Conclusion = adminapi.ConclusionUnknown
				}},
				{"outcome from a native rather than transcoded call", func(_ *config.Config, _ *server.LiveSnapshot, f *adminapi.Diagnosis) {
					ev := grpcMappingEvidence(*f)
					outcome := *ev.GRPC
					outcome.Mode = "native"
					ev.GRPC = &outcome
				}},
				{"malformed descriptor identity", func(_ *config.Config, _ *server.LiveSnapshot, f *adminapi.Diagnosis) {
					ev := grpcMappingEvidence(*f)
					outcome := *ev.GRPC
					outcome.Descriptor = "not-a-descriptor"
					ev.GRPC = &outcome
				}},
				{"duplicate correlated outcome", func(_ *config.Config, _ *server.LiveSnapshot, f *adminapi.Diagnosis) {
					f.Evidence = append(f.Evidence, *grpcMappingEvidence(*f))
				}},
				{"installed descriptor differs", func(_ *config.Config, live *server.LiveSnapshot, _ *adminapi.Diagnosis) {
					live.GRPCDescriptorMatches = func(string, string) bool { return false }
				}},
				{"source uses reflection", func(cfg *config.Config, _ *server.LiveSnapshot, _ *adminapi.Diagnosis) {
					cfg.Servers[0].Locations[2].GRPCTranscode.UseReflection = true
				}},
				{"source already has an override", func(cfg *config.Config, _ *server.LiveSnapshot, _ *adminapi.Diagnosis) {
					cfg.Servers[0].Locations[2].GRPCTranscode.UnaryMapping = &want
				}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					source, err := config.Parse(cfg)
					if err != nil {
						t.Fatal(err)
					}
					live := deps.LiveSnapshot()
					correlated := finding
					correlated.Evidence = slices.Clone(finding.Evidence)
					tc.change(source, &live, &correlated)
					if recipe, err := s.deriveGRPCMappingProposal(source, live, correlated, req.Selective.Intent); err == nil {
						t.Fatalf("unsafe mapping review offered: %+v", recipe)
					}
				})
			}
			review := callRouteProposal(t, s, req)
			if review.Patch != nil || review.Selective.Edit.Before != before || review.Selective.Edit.After != after {
				t.Fatalf("unexpected mapping edit: %+v", review)
			}
			bound := bindSelectiveReview(req, review)
			export := callRouteProposal(t, s, bound)
			op := export.Patch
			if op == nil || op.ServerNames == nil || op.UnaryMapping == nil || config.GRPCUnaryMapping(*op.UnaryMapping) != want {
				t.Fatalf("unexpected native handoff: %+v", op)
			}
			patch := patchApplyRequest{BaseVersion: bound.BaseVersion, Ops: []patchRequest{{
				Op: op.Op, Listen: op.Listen, ServerNames: *op.ServerNames,
				MatchType: op.MatchType, Path: op.Path, UnaryMapping: op.UnaryMapping,
			}}}
			if got := submitSelectivePatch(t, s, "/api/config/patch/preview", patch); got.Code != http.StatusBadRequest {
				t.Fatalf("missing review accepted: %d %s", got.Code, got.Body)
			}
			patch.ProposalReview = &bound
			got := submitSelectivePatch(t, s, "/api/config/patch/preview", patch)
			var plan patchPreviewResponse
			if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &plan) != nil ||
				!plan.Valid || plan.ProposalSharingAcknowledgement == "" {
				t.Fatalf("bound preview did not require acknowledgement: %d %s", got.Code, got.Body)
			}
			if err := os.WriteFile(descriptor, descriptorFixture, 0o600); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := os.WriteFile(descriptor, raw, 0o600); err != nil {
					t.Error(err)
				}
			}()
			if got := callRouteProposalError(t, s, bound); got.Error.Code != adminapi.CodeStaleEvidence {
				t.Fatalf("changed descriptor accepted: %+v", got)
			}
		})
	}
}
