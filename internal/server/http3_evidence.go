// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"sync/atomic"
	"time"
)

const ListenerProtocolWindow = time.Minute

type ListenerHTTP3State struct {
	Configured bool
	Active     bool
	AltSvcMode string
	Failure    HTTP3Failure
	FailedAt   time.Time
}

func (b BoundListenerInfo) HTTP3State() ListenerHTTP3State {
	state := b.altSvc.snapshot()
	return ListenerHTTP3State{
		Configured: b.h3Configured,
		Active:     b.H3 && state.mode == AltSvcAdvertise,
		AltSvcMode: altSvcModeString(state.mode),
		Failure:    state.failure,
		FailedAt:   state.failedAt,
	}
}

type ListenerProtocolObservation struct {
	Protocol             string
	ActivationID         uint64
	ConnectionActivation uint64
	At                   time.Time
}

type listenerProtocolHistory struct {
	// Two activation samples per protocol; late draining handlers cannot
	// overwrite the current activation. Bursts share one sample per second.
	protocols [3]atomic.Pointer[[2]ListenerProtocolObservation]
}

func (h *listenerProtocolHistory) observe(major int, activation, connection uint64, at time.Time) {
	names := [...]string{"http/1.1", "h2", "h3"}
	if major < 1 || major > len(names) {
		return
	}
	slot := &h.protocols[major-1]
	for {
		before := slot.Load()
		var next [2]ListenerProtocolObservation
		if before != nil {
			next = *before
		}
		if activation < next[1].ActivationID {
			return
		}
		idx := 0
		switch {
		case activation > next[0].ActivationID:
			next[1] = next[0]
		case activation < next[0].ActivationID:
			idx = 1
		}
		if activation == next[idx].ActivationID {
			elapsed := at.Sub(next[idx].At)
			// Keep the current-connection sample ahead of reused or unknown
			// connections until its evidence window expires.
			fresh := major == 3 && connection == activation
			wasFresh := major == 3 && next[idx].ConnectionActivation == activation
			if wasFresh && !fresh && elapsed <= ListenerProtocolWindow ||
				fresh == wasFresh && elapsed < time.Second {
				return
			}
		}
		next[idx] = ListenerProtocolObservation{
			Protocol: names[major-1], ActivationID: activation, ConnectionActivation: connection, At: at,
		}
		if slot.CompareAndSwap(before, new(next)) {
			return
		}
	}
}

func (b BoundListenerInfo) ProtocolObservations(activation uint64, now time.Time) []ListenerProtocolObservation {
	if b.protocols == nil {
		return nil
	}
	var out []ListenerProtocolObservation
	for i := range b.protocols.protocols {
		if pair := b.protocols.protocols[i].Load(); pair != nil {
			for _, sample := range pair {
				if sample.ActivationID != 0 && sample.ActivationID <= activation &&
					!sample.At.After(now) && now.Sub(sample.At) <= ListenerProtocolWindow {
					out = append(out, sample)
				}
			}
		}
	}
	return out
}
