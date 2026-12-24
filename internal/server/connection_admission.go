// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"math"
	"time"
)

// ConnectionAdmission is local to one gate and cap period. The cap queues;
// transport handshakes and socket backlog outcomes are outside this owner.
type ConnectionAdmission struct {
	Limit, Active, Waiting int
	Queued                 uint64
	Since, SampledAt       time.Time
}

type admissionHistory struct {
	since   time.Time
	queued  uint64
	waiting int
}

func (h *admissionHistory) reset() {
	h.since = time.Now()
	h.queued = 0
}

func (h *admissionHistory) wait() {
	h.waiting++
	if h.queued < math.MaxUint64 {
		h.queued++
	}
}

func (h *admissionHistory) snapshot(limit, active int) ConnectionAdmission {
	return ConnectionAdmission{
		Limit: limit, Active: active, Waiting: h.waiting, Queued: h.queued,
		Since: h.since, SampledAt: time.Now(),
	}
}

func (info BoundListenerInfo) TCPAdmission() (ConnectionAdmission, bool) {
	if info.connLimiter == nil {
		return ConnectionAdmission{}, false
	}
	return info.connLimiter.admission()
}

func (info BoundListenerInfo) QUICAdmission() (ConnectionAdmission, bool) {
	if gate, ok := info.quic.(interface {
		admission() (ConnectionAdmission, bool)
	}); ok && !info.QUICAdmissionDegraded() {
		return gate.admission()
	}
	return ConnectionAdmission{}, false
}

func (info BoundListenerInfo) QUICAdmissionDegraded() bool {
	return info.H3Degraded || info.quicDegraded != nil && info.quicDegraded.Load()
}
