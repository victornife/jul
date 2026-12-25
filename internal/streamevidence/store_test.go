// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package streamevidence

import (
	"sync"
	"testing"
	"time"
)

func TestNativeEvidenceWindowAndCapacity(t *testing.T) {
	s := New()
	scope := Scope{Protocol: "grpc", Route: "old"}
	active := s.Start(Record{Scope: scope, Activation: 1}, true)
	if ref := active.Reference(); ref == "" || New().Read(scope, ref, time.Now()).ReferenceLocal {
		t.Fatal("reference did not bind to one boot-local owner")
	}
	var evicted string
	for i := 0; i < Capacity*2; i++ {
		h := s.Start(Record{Scope: Scope{Protocol: "grpc", Route: "new"}, Activation: 2}, true)
		if i == 0 {
			evicted = h.Reference()
		}
		h.Progress(true, 1)
		h.Finish("headers", "upstream_status", "")
	}
	in := s.Read(Scope{Protocol: "grpc"}, "", time.Now())
	if len(in.Records) != Capacity+1 || !in.RecentFull || !in.RecentOverwritten {
		t.Fatalf("unexpected retained count: %d, wrap=%v, overwritten=%v", len(in.Records), in.RecentFull, in.RecentOverwritten)
	}
	if got := s.Read(Scope{Protocol: "grpc"}, evicted, time.Now()); len(got.Records) != 0 || !got.ReferenceLocal {
		t.Fatal("ring overwrite failed to distinguish an evicted reference from a different boot")
	}
	in = s.Read(scope, active.Reference(), time.Now().Add(2*Window))
	if len(in.Records) != 1 || in.Records[0].Activation != 1 {
		t.Fatal("long-lived active entry expired or lost its activation")
	}
	active.Finish("relay", "peer_read_eof", "")
	if got := s.Read(scope, active.Reference(), time.Now().Add(2*Window)); len(got.Records) != 0 {
		t.Fatal("terminal reference escaped retention window")
	}
}

func TestNativeEvidenceWindowOnlyReportsActualOverwrites(t *testing.T) {
	s := New()
	for range Capacity {
		s.Note(Record{})
	}
	if got := s.Read(Scope{}, "", time.Now()); !got.RecentFull || got.RecentOverwritten {
		t.Fatalf("filling the ring does not evict evidence: %+v", got)
	}
	s.Note(Record{})
	if got := s.Read(Scope{}, "", time.Now().Add(2*Window)); !got.RecentFull || got.RecentOverwritten {
		t.Fatalf("expired evictions do not limit the current window: %+v", got)
	}
}

func TestNativeEvidenceActiveSaturationAndCleanup(t *testing.T) {
	s := New()
	all := make([]*Handle, Capacity+8)
	for i := range all {
		all[i] = s.Start(Record{Scope: Scope{Protocol: "tcp"}}, true)
	}

	active := s.Read(Scope{Protocol: "tcp"}, "", time.Now())
	if len(active.Records) != Capacity || active.ActiveOmitted != 8 || all[Capacity].Reference() != "" {
		t.Fatalf("wrong saturation: retained=%d omitted=%d", len(active.Records), active.ActiveOmitted)
	}
	var wg sync.WaitGroup
	for _, h := range all {
		wg.Go(func() {
			h.Progress(true, 1)
			h.Finish("relay", "peer_read_eof", "")
			h.Finish("", "", "")
		})
	}
	wg.Wait()
	done := s.Read(Scope{Protocol: "tcp"}, "", time.Now())
	if done.ActiveOmitted != 0 || len(done.Records) != Capacity {
		t.Fatal("active bookkeeping leaked under churn")
	}
	for _, r := range done.Records {
		if r.Ended.IsZero() || r.Up != 1 {
			t.Fatal("incomplete terminal observation")
		}
	}

}

func TestSaturatedStoreRetainsScopedTerminalRefusal(t *testing.T) {
	s := New()
	for i := 0; i < Capacity; i++ {
		s.Start(Record{Scope: Scope{Protocol: "tcp", Listen: ":1000"}}, true)
	}
	for _, protocol := range []string{"tcp", "grpc"} {
		scope := Scope{Protocol: protocol, Listen: ":2000"}
		h := s.Start(Record{Scope: scope, Activation: 7}, true)
		if h.Retained() || h.Reference() != "" {
			t.Fatal("saturated handle should not claim an active slot")
		}
		h.Update(func(r *Record) { r.Pool = "edge" })
		h.Finish("upstream_admission", "admission_refused", "capacity")
		got := s.Read(scope, "", time.Now())
		if len(got.Records) != 1 || got.Records[0].Outcome != "admission_refused" ||
			got.Records[0].Pool != "edge" || got.Records[0].Activation != 7 {
			t.Fatalf("%s refusal lost: %+v", protocol, got)
		}
	}
}
