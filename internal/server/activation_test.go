// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"crypto/x509"
	"strings"
	"testing"
	"time"

	"jul/internal/backendtls"
	"jul/internal/config"
	"jul/internal/waf"
)

func TestLiveSnapshotBindsBackendTLSInputsToServingGeneration(t *testing.T) {
	s := &Server{}
	s.publishRuntimeStateDirect(1)
	if s.LiveSnapshot().BackendTLSMatches("proxy", "first", nil) {
		t.Fatal("snapshot without loaded inputs accepted a policy")
	}
	roots := x509.NewCertPool()
	first := LoadedHandlerInput{RouteID: "proxy", Identity: "tls:first", RootCAs: roots}
	s.storeRuntimeState(&runtimeState{
		Generation: 1, handlerInputs: []LoadedHandlerInput{{Identity: "unrelated"}, first},
	})
	old := s.LiveSnapshot()
	s.storeRuntimeState(&runtimeState{
		Generation: 2, handlerInputs: []LoadedHandlerInput{{RouteID: "proxy", Identity: "tls:second", RootCAs: roots}},
	})
	current := s.LiveSnapshot()
	if !old.BackendTLSMatches("proxy", "first", roots.Clone()) ||
		!current.BackendTLSMatches("proxy", "second", roots) ||
		current.BackendTLSMatches("proxy", "first", roots) ||
		old.BackendTLSMatches("proxy", "first", nil) ||
		old.BackendTLSMatches("other-route", "first", roots) ||
		old.BackendTLSMatches("", "first", roots) {
		t.Fatal("policy check was not bound to the exact route, roots, and published snapshot")
	}
	s.storeRuntimeState(&runtimeState{Generation: 3, handlerInputs: []LoadedHandlerInput{first, first}})
	if s.LiveSnapshot().BackendTLSMatches("proxy", "first", roots) {
		t.Fatal("matching duplicate route identities accepted an ambiguous binding")
	}
}

func TestLiveSnapshotBindsTrafficTLSOwnerIndependentlyOfReloadFingerprint(t *testing.T) {
	s := &Server{}
	prior := backendtls.NewTransportEvidence(nil, "https")
	next := backendtls.NewTransportEvidence(nil, "grpc")
	s.storeRuntimeState(&runtimeState{Generation: 1, handlerInputs: []LoadedHandlerInput{
		{TLSRouteID: "catalog", TLSEvidence: prior},
		{Identity: "unrelated"},
	}})
	old := s.LiveSnapshot()
	s.storeRuntimeState(&runtimeState{Generation: 2, handlerInputs: []LoadedHandlerInput{
		{TLSRouteID: "catalog", TLSEvidence: next},
	}})
	current := s.LiveSnapshot()
	if old.BackendTLSEvidence("catalog") != prior || current.BackendTLSEvidence("catalog") != next ||
		old.BackendTLSEvidence("wrong-route") != nil || current.BackendTLSEvidence("") != nil {
		t.Fatal("evidence did not follow the exact installed route for each generation")
	}
	s.storeRuntimeState(&runtimeState{Generation: 3, handlerInputs: []LoadedHandlerInput{
		{TLSRouteID: "catalog", TLSEvidence: prior},
		{TLSRouteID: "catalog", TLSEvidence: next},
	}})
	if s.LiveSnapshot().BackendTLSEvidence("catalog") != nil {
		t.Fatal("an ambiguous owner established traffic evidence")
	}
}

func TestLiveSnapshotBindsGRPCDescriptorToExactRouteAndGeneration(t *testing.T) {
	s := &Server{}
	prior, next := strings.Repeat("a", 64), strings.Repeat("b", 64)
	loaded := func(route, digest string) LoadedHandlerInput {
		return LoadedHandlerInput{RouteID: route, Identity: "tls:none;descriptors:" + digest}
	}
	s.storeRuntimeState(&runtimeState{Generation: 1, handlerInputs: []LoadedHandlerInput{
		loaded("control", next), loaded("reviewed", prior),
	}})
	old := s.LiveSnapshot()
	s.storeRuntimeState(&runtimeState{Generation: 2, handlerInputs: []LoadedHandlerInput{
		loaded("reviewed", next),
	}})
	current := s.LiveSnapshot()
	if !old.GRPCDescriptorMatches("reviewed", prior) || old.GRPCDescriptorMatches("reviewed", next) ||
		!current.GRPCDescriptorMatches("reviewed", next) || current.GRPCDescriptorMatches("reviewed", prior) ||
		current.GRPCDescriptorMatches("reviewed", next[:12]) || current.GRPCDescriptorMatches("missing", next) {
		t.Fatal("descriptor review did not respect the exact route, digest, and serving snapshot")
	}
	s.storeRuntimeState(&runtimeState{Generation: 3, handlerInputs: []LoadedHandlerInput{
		loaded("reviewed", next), loaded("reviewed", next),
	}})
	if s.LiveSnapshot().GRPCDescriptorMatches("reviewed", next) {
		t.Fatal("duplicate route identities must not establish descriptor provenance")
	}
}

func TestStoreRuntimeStateStampsActivation(t *testing.T) {
	s := &Server{}
	s.storeRuntimeState(&runtimeState{Generation: 1, EffectiveVersion: "ev1:a"})
	first := s.LiveSnapshot().ActivatedAt
	firstID := s.LiveSnapshot().ActivationID
	if first.IsZero() {
		t.Fatal("first publication has no activation time")
	}

	time.Sleep(2 * time.Millisecond)
	s.storeRuntimeState(&runtimeState{Generation: 1, EffectiveVersion: "ev1:a"})
	if got := s.LiveSnapshot().ActivatedAt; !got.Equal(first) {
		t.Fatalf("republishing the same generation and version moved activation from %v to %v", first, got)
	}
	if firstID == 0 || s.LiveSnapshot().ActivationID != firstID {
		t.Fatal("metadata-only refresh changed or omitted the activation identity")
	}
	s.storeRuntimeState(&runtimeState{Generation: 1, EffectiveVersion: "ev1:a", newActivation: true})
	if got := s.LiveSnapshot(); got.ActivationID <= firstID || !got.PublishedAt.After(first) ||
		got.PreviousPublication != (ServingPublication{Generation: 1, ActivationID: firstID, At: first, EffectiveVersion: "ev1:a"}) {
		t.Fatal("same-fingerprint publication did not advance the activation identity")
	}

	for _, next := range []*runtimeState{
		{Generation: 1, EffectiveVersion: "ev1:b"}, // pacing-only publication: same generation, new version
		{Generation: 4, EffectiveVersion: "ev1:b"},
	} {
		before := s.LiveSnapshot()
		time.Sleep(2 * time.Millisecond)
		s.storeRuntimeState(next)
		if got := s.LiveSnapshot().ActivatedAt; !got.After(before.ActivatedAt) {
			t.Fatalf("generation %d version %s kept activation %v", next.Generation, next.EffectiveVersion, got)
		}
		if got := s.LiveSnapshot(); got.ActivationID <= before.ActivationID ||
			got.PreviousPublication != (ServingPublication{Generation: before.Generation, ActivationID: before.ActivationID, At: before.PublishedAt,
				EffectiveVersion: before.EffectiveVersion}) {
			t.Fatalf("publication did not retain actual predecessor: %+v", got.PreviousPublication)
		}
	}
}

func TestWAFVerificationPublicationRetainsOnlyTheInstalledPredecessor(t *testing.T) {
	candidate := &waf.InstalledVerification{Generation: 2, Routes: map[string]waf.VerificationRoute{"affected": {
		Scope: "global", Policy: waf.VerificationPolicy{Policy: "deployed-candidate"},
	}}}
	restored := &waf.InstalledVerification{Generation: 3}
	var generations []uint64
	s := &Server{WAFVerificationPublication: func(generation uint64, _ *config.Config) *waf.InstalledVerification {
		generations = append(generations, generation)
		switch generation {
		case 2:
			return candidate
		case 3:
			return restored
		}
		return nil
	}}
	s.storeRuntimeState(&runtimeState{Generation: 2, EffectiveVersion: "ev1:candidate"})
	promoted := s.LiveSnapshot()
	s.storeRuntimeState(&runtimeState{Generation: 2, EffectiveVersion: "ev1:candidate"})
	s.storeRuntimeState(&runtimeState{Generation: 3, EffectiveVersion: "ev1:baseline"})
	previous := s.LiveSnapshot().PreviousPublication
	if len(generations) != 2 || generations[0] != 2 || generations[1] != 3 ||
		previous.Generation != promoted.Generation || previous.ActivationID != promoted.ActivationID ||
		previous.EffectiveVersion != promoted.EffectiveVersion || previous.WAF != candidate {
		t.Fatalf("installed predecessor=%+v; WAF identities captured at %v", previous, generations)
	}
}

func TestRecordPublicationIdentity(t *testing.T) {
	before := LiveSnapshot{Generation: 2, ActivationID: 8}
	after := LiveSnapshot{Generation: 2, ActivationID: 9}
	var result ReloadResult
	recordPublicationIdentity(&result, before, after)
	if result.PublicationActivation != 9 {
		t.Fatalf("publication identity = %d, want 9", result.PublicationActivation)
	}
	result = ReloadResult{}
	recordPublicationIdentity(&result, after, after)
	if result.PublicationActivation != 0 {
		t.Fatal("unchanged identity was attributed to this publication")
	}
}
