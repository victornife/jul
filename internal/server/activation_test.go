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
	if first.IsZero() {
		t.Fatal("first publication has no activation time")
	}

	time.Sleep(2 * time.Millisecond)
	s.storeRuntimeState(&runtimeState{Generation: 1, EffectiveVersion: "ev1:a"})
	if got := s.LiveSnapshot().ActivatedAt; !got.Equal(first) {
		t.Fatalf("republishing the same generation and version moved activation from %v to %v", first, got)
	}

	for _, next := range []*runtimeState{
		{Generation: 1, EffectiveVersion: "ev1:b"}, // pacing-only publication: same generation, new version
		{Generation: 2, EffectiveVersion: "ev1:b"},
	} {
		before := s.LiveSnapshot().ActivatedAt
		time.Sleep(2 * time.Millisecond)
		s.storeRuntimeState(next)
		if got := s.LiveSnapshot().ActivatedAt; !got.After(before) {
			t.Fatalf("generation %d version %s kept activation %v", next.Generation, next.EffectiveVersion, got)
		}
	}
}
