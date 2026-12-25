// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"slices"
	"testing"
	"time"
)

func TestListenerProtocolsSeparateDrainingActivations(t *testing.T) {
	h := &listenerProtocolHistory{}
	b := BoundListenerInfo{protocols: h}
	now := time.Now()
	h.observe(3, 1, 0, now.Add(-5*time.Second))
	h.observe(3, 3, 1, now.Add(-4100*time.Millisecond))
	h.observe(3, 3, 3, now.Add(-4*time.Second))
	h.observe(3, 2, 2, now.Add(-3*time.Second))
	h.observe(3, 1, 1, now.Add(-2*time.Second))
	h.observe(3, 2, 2, now)
	h.observe(3, 3, 2, now)
	h.observe(2, 2, 0, now.Add(-2*time.Minute))
	h.observe(2, 3, 0, now)
	h.observe(2, 3, 0, now.Add(500*time.Millisecond))
	want := []ListenerProtocolObservation{
		{Protocol: "h2", ActivationID: 3, At: now},
		{Protocol: "h3", ActivationID: 3, ConnectionActivation: 3, At: now.Add(-4 * time.Second)},
		{Protocol: "h3", ActivationID: 2, ConnectionActivation: 2, At: now},
	}
	if got := b.ProtocolObservations(3, now); !slices.Equal(got, want) {
		t.Fatalf("recent current and older observations = %+v, want %+v", got, want)
	}
	if got := b.ProtocolObservations(2, now); !slices.Equal(got, want[2:]) {
		t.Fatalf("future activation was disclosed: %+v", got)
	}
	if got := b.ProtocolObservations(3, now.Add(ListenerProtocolWindow+time.Nanosecond)); len(got) != 0 {
		t.Fatalf("expired observations were disclosed: %+v", got)
	}
}

func BenchmarkListenerProtocolsCoalesced(b *testing.B) {
	h := &listenerProtocolHistory{}
	now := time.Now()
	h.observe(3, 1, 1, now)
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			h.observe(3, 1, 1, now)
		}
	})
}
