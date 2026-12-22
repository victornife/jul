// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"testing"
	"time"
)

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
	if got := s.LiveSnapshot().ActivationID; got <= firstID {
		t.Fatal("same-fingerprint publication did not advance the activation identity")
	}

	for _, next := range []*runtimeState{
		{Generation: 1, EffectiveVersion: "ev1:b"}, // pacing-only publication: same generation, new version
		{Generation: 2, EffectiveVersion: "ev1:b"},
	} {
		before := s.LiveSnapshot().ActivatedAt
		beforeID := s.LiveSnapshot().ActivationID
		time.Sleep(2 * time.Millisecond)
		s.storeRuntimeState(next)
		if got := s.LiveSnapshot().ActivatedAt; !got.After(before) {
			t.Fatalf("generation %d version %s kept activation %v", next.Generation, next.EffectiveVersion, got)
		}
		if got := s.LiveSnapshot().ActivationID; got <= beforeID {
			t.Fatalf("publication did not advance activation identity: %d -> %d", beforeID, got)
		}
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
