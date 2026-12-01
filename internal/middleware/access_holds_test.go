// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// heldSink counts holds, releases and records; retired makes HoldAccessSink
// report the sink as already retired.
type heldSink struct {
	holds, releases int
	retired         bool
	records         []AccessRecord
}

func (s *heldSink) Log(rec AccessRecord) { s.records = append(s.records, rec) }

func (s *heldSink) HoldAccessSink() func() {
	if s.retired {
		return nil
	}
	s.holds++
	return func() { s.releases++ }
}

func TestAccessSinkSetReservationOwnership(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

	t.Run("non-retirable sets need no reservation", func(t *testing.T) {
		var nilSet *AccessSinkSet
		plain := NewAccessSinkSet(&captureSink{})
		if nilSet.Reserve() != nil || plain.Reserve() != nil {
			t.Fatal("a set without retirable sinks returned a reservation")
		}
		var h http.Handler = ok
		if _, wrapped := WithAccessSinks(h, plain).(AccessReserver); wrapped {
			t.Fatal("a non-retirable set was exposed for reservation")
		}
		if _, wrapped := WithAccessSinks(h, nil).(AccessReserver); wrapped {
			t.Fatal("a nil set was exposed for reservation")
		}
		var nilHolds *AccessHolds
		nilHolds.Release()
	})

	t.Run("pre-dispatch reservation is claimed and released once", func(t *testing.T) {
		sink, plain := &heldSink{}, &captureSink{}
		set := NewAccessSinkSet(sink, plain)
		handler := WithAccessSinks(AccessLogSet(set)(ok), set)
		r, isReserver := handler.(AccessReserver)
		if !isReserver || r.AccessSinks() != set {
			t.Fatal("handler does not expose its sink set")
		}
		holds := set.Reserve()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req = req.WithContext(WithAccessHolds(req.Context(), nil, holds))
		handler.ServeHTTP(httptest.NewRecorder(), req)
		holds.Release() // the server's unconditional release after the request
		if sink.holds != 1 || sink.releases != 1 || len(sink.records) != 1 || len(plain.records) != 1 {
			t.Fatalf("holds=%d releases=%d records=%d plain=%d", sink.holds, sink.releases, len(sink.records), len(plain.records))
		}
	})

	t.Run("unclaimed reservation is released once", func(t *testing.T) {
		sink := &heldSink{}
		set := NewAccessSinkSet(sink)
		holds := set.Reserve()
		holds.Release()
		holds.Release()
		if sink.holds != 1 || sink.releases != 1 || len(sink.records) != 0 {
			t.Fatalf("holds=%d releases=%d records=%d", sink.holds, sink.releases, len(sink.records))
		}
	})

	t.Run("reservations accumulate per set in the context", func(t *testing.T) {
		sinkA, sinkB := &heldSink{}, &heldSink{}
		setA, setB := NewAccessSinkSet(sinkA), NewAccessSinkSet(sinkB)
		base := context.Background()
		if WithAccessHolds(base) != base || WithAccessHolds(base, nil) != base {
			t.Fatal("empty reservations changed the context")
		}
		holdsA, holdsB := setA.Reserve(), setB.Reserve()
		ctx := WithAccessHolds(WithAccessHolds(base, holdsA), holdsB)
		if claimAccessHolds(ctx, setB) != holdsB || claimAccessHolds(ctx, setA) != holdsA {
			t.Fatal("reservations were not found by set")
		}
		if claimAccessHolds(ctx, setA) != nil {
			t.Fatal("a reservation was claimed twice")
		}
	})

	t.Run("without a reservation the access log reserves its own", func(t *testing.T) {
		sink := &heldSink{}
		set := NewAccessSinkSet(sink)
		AccessLogSet(set)(ok).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
		if sink.holds != 1 || sink.releases != 1 || len(sink.records) != 1 {
			t.Fatalf("holds=%d releases=%d records=%d", sink.holds, sink.releases, len(sink.records))
		}
	})

	t.Run("a retired sink is skipped while others still record", func(t *testing.T) {
		retired, plain := &heldSink{retired: true}, &captureSink{}
		set := NewAccessSinkSet(retired, plain)
		AccessLogSet(set)(ok).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
		if len(retired.records) != 0 || len(plain.records) != 1 {
			t.Fatalf("retired=%d plain=%d", len(retired.records), len(plain.records))
		}
	})
}
