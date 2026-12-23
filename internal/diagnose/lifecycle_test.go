// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package diagnose

import (
	"testing"
	"time"

	"jul/internal/adminapi"
)

func TestLifecycleCacheJoinsOnlyTheNativeExchange(t *testing.T) {
	now := time.Now()
	r := Record{Generation: 3, CacheExchange: 4, Time: now, Listen: ":8080", Method: "GET", Host: "example.com"}
	hit := CacheDecision{Reason: "fresh_hit", Exchange: 4, Time: now, Generation: 3, Listen: ":8080",
		Method: "GET", RecordedHost: "example.com:8080", RequestID: "reused-by-client", HasQuery: true}
	refresh, other := hit, hit
	refresh.Refresh, refresh.Reason = true, "response_stored"
	other.Exchange--
	for _, tc := range []struct {
		name string
		in   CacheInput
		edit func(*Record)
		want string
	}{
		{"native hit", CacheInput{Decisions: []CacheDecision{refresh, hit, other}}, nil, "observed"},
		{"client id is not a join", CacheInput{Decisions: []CacheDecision{refresh, other}}, nil, "not_observed"},
		{"conflicting listener", CacheInput{Decisions: []CacheDecision{hit}}, func(r *Record) { r.Listen = ":8081" }, "conflicting"},
		{"conflicting attempt", CacheInput{Decisions: []CacheDecision{hit}}, func(r *Record) { r.AttemptsTotal++ }, "conflicting"},
		{"retained after overwrite", CacheInput{Decisions: []CacheDecision{hit}, Overwritten: true}, nil, "observed"},
		{"evicted after overwrite", CacheInput{Decisions: []CacheDecision{other}, Overwritten: true}, nil, "partial"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exchange := r
			if tc.edit != nil {
				tc.edit(&exchange)
			}
			d := adminapi.Diagnosis{
				Scope: adminapi.DiagnosisScope{RequestID: hit.RequestID},
				Lifecycle: &adminapi.DiagnosisLifecycle{
					CacheState: "not_observed", DispatchState: "not_observed", AttemptsTotal: exchange.AttemptsTotal,
				},
			}
			LifecycleCache(&d, tc.in, exchange)
			if d.Lifecycle.CacheState != tc.want {
				t.Fatalf("cache state = %s, want %s", d.Lifecycle.CacheState, tc.want)
			}
			if tc.in.Overwritten && len(d.Limitations) == 0 {
				t.Fatal("missing overwrite limitation")
			}
			if tc.want == "observed" {
				if d.Lifecycle.DispatchState != "not_run" || len(d.Evidence) != 1 || d.Evidence[0].Decision == nil ||
					!d.Evidence[0].Decision.HasQuery || d.Evidence[0].Decision.Background {
					t.Fatalf("request's hit was not distinguished from background context: %+v", d)
				}
			} else if len(d.Evidence) != 0 || d.Lifecycle.DispatchState != "not_observed" {
				t.Fatalf("unbound cache data changed the exchange: %+v", d)
			}
		})
	}
}
