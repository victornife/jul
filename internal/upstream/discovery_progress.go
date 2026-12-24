// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import (
	"errors"
	"net"
	"time"

	"jul/internal/egress"
)

type DiscoveryOutcome string

const (
	DiscoveryAccepted DiscoveryOutcome = "accepted"
	DiscoveryFailed   DiscoveryOutcome = "failed"
	DiscoveryEmpty    DiscoveryOutcome = "empty"
	DiscoveryDenied   DiscoveryOutcome = "egress_denied"
)

// DiscoveryProgress is one bounded worker's refresh state. MemberSource
// survives a worker swap only to explain why the pool still has members.
type DiscoveryProgress struct {
	Worker, EgressGeneration uint64
	Provider, MemberSource   string
	Refreshing, Changed      bool
	Outcome                  DiscoveryOutcome
	AcceptedAt, FinishedAt   time.Time
	RecoveredAt              time.Time
}

func (p *Pool) resetDiscoveryProgress() {
	source := p.discoveryProgress.MemberSource
	if source == "worker" {
		source = "previous_worker"
	}
	p.discoveryProgress = DiscoveryProgress{MemberSource: source}
}

func (p *Pool) seedDiscoveryTargets(targets []Target) {
	p.discoveryMu.Lock()
	defer p.discoveryMu.Unlock()
	p.UpdateTargets(targets)
	p.discoveryProgress.MemberSource = "preflight"
}

func (p *Pool) startDiscoveryRead(epoch uint64) bool {
	p.discoveryMu.Lock()
	defer p.discoveryMu.Unlock()
	if !p.discoveryGenerationCurrent(epoch) {
		return false
	}
	p.discoveryProgress.Refreshing = true
	return true
}

func (p *Pool) finishDiscoveryRead(epoch uint64, err error) bool {
	p.discoveryMu.Lock()
	defer p.discoveryMu.Unlock()
	if !p.discoveryGenerationCurrent(epoch) {
		return false
	}
	progress := &p.discoveryProgress
	result := DiscoveryEmpty
	if err != nil {
		result = DiscoveryFailed
		switch progress.Provider {
		case "dns", "dns_srv":
			// Go reports both NXDOMAIN and NODATA as not found. Record the
			// absence of targets without changing the refresh error path.
			var lookup *net.DNSError
			if errors.As(err, &lookup) && lookup.IsNotFound {
				result = DiscoveryEmpty
			}
		case "consul", "kubernetes":
			var blocked *egress.BlockError
			if progress.EgressGeneration != 0 && errors.As(err, &blocked) && blocked.Subsystem == egress.SubsystemDiscovery {
				result = DiscoveryDenied
			}
		}
	}
	progress.Outcome, progress.Refreshing = result, false
	progress.FinishedAt = time.Now()
	progress.RecoveredAt = time.Time{}
	return true
}
