// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package diagnose

import (
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/middleware"
)

func TestLifecycleCacheJoinsOnlyTheNativeExchange(t *testing.T) {
	now := time.Now()
	r := Record{Generation: 3, CacheExchange: 4, Time: now, Listen: ":8080", Method: "GET", Host: "example.com"}
	hit := CacheDecision{Reason: "fresh_hit", Exchange: 4, Time: now, Generation: 3, Listen: ":8080",
		Method: "GET", RecordedHost: "example.com:8080", RequestID: "reused-by-client", HasQuery: true}
	refresh, other := hit, hit
	refresh.Refresh, refresh.Reason = true, "response_stored"
	other.Exchange--
	stale := hit
	stale.Reason = "stale_if_error_reuse"
	tooMany := make([]CacheDecision, MaxCacheDecisions+1)
	for i := range tooMany {
		tooMany[i] = stale
	}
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
		{"relayed response conflicts with reuse", CacheInput{Decisions: []CacheDecision{stale}, Overwritten: true}, func(r *Record) { r.Responder = "origin:80" }, "conflicting"},
		{"fresh and stale cannot both serve the exchange", CacheInput{Decisions: []CacheDecision{stale, hit}}, nil, "conflicting"},
		{"exact evidence still bounded", CacheInput{Decisions: tooMany, Overwritten: true}, nil, "partial"},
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

func TestLifecycleTailDoesNotAttributeAnIncompleteAttemptList(t *testing.T) {
	r := Record{
		RouteID: "catalog", Status: 200, AttemptsTotal: 2, AttemptsTruncated: true, Responder: "origin-b:80",
		Attempts: []adminapi.DiagnosisAttempt{{N: 1, Backend: "origin-a:80", Outcome: "upstream_connect_failed"}},
	}
	got, ok := LifecycleTail(r)
	if !ok || got.DispatchState != "partial" || got.LastStage != "upstream" ||
		len(got.Attempts) != 1 || got.Attempts[0] != r.Attempts[0] || got.Responder != "" {
		t.Fatalf("want the retained attempt without attribution: %+v, valid=%t", got, ok)
	}
	r.AttemptsTruncated = false
	if got, ok := LifecycleTail(r); ok {
		t.Fatalf("accepted a record whose count contradicts its completeness: %+v", got)
	}
}

func TestLifecycleTransportCannotOverrideExplicitNonDispatch(t *testing.T) {
	r := Record{RouteID: "echo", Generation: 3, Listen: ":8080", UpstreamNotAttempted: middleware.UpstreamNotAttemptedNoBackend,
		GRPC: middleware.GRPCRequestOutcome{Mode: "transcoded", Outcome: "transport_failure", Backend: "origin:9000"},
	}
	projection, ok := LifecycleTail(r)
	if !ok {
		t.Fatal("explicit non-dispatch without any attempt should be valid")
	}
	d := adminapi.Diagnosis{Lifecycle: &projection}
	LifecycleFeatureDetails(&d, Input{
		Target: adminapi.DiagnosisTarget{Generation: 3}, GRPCEnabled: true,
		Simulation: Simulation{Selected: &adminapi.DiagnosisSelection{RouteID: "echo", Action: "grpc_transcode"}, ServingListen: ":8080"},
	}, r)
	if projection.DispatchState != "not_run" || projection.LastStage != "route" || len(d.Evidence) != 0 || len(d.Limitations) == 0 {
		t.Fatalf("conflicting transport evidence was not withheld: %+v, %+v", projection, d.Limitations)
	}
}
