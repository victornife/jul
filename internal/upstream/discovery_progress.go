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
	DiscoveryAccepted         DiscoveryOutcome = "accepted"
	DiscoveryAcceptedEmpty    DiscoveryOutcome = "accepted_empty"
	DiscoveryFailed           DiscoveryOutcome = "failed"
	DiscoveryEmpty            DiscoveryOutcome = "empty"
	DiscoveryDenied           DiscoveryOutcome = "egress_denied"
	DiscoveryPermissionDenied DiscoveryOutcome = "permission_denied"
)

var errKubernetesDiscoveryPermission = errors.New("kubernetes: API permission denied")

func (o DiscoveryOutcome) Accepted() bool {
	return o == DiscoveryAccepted || o == DiscoveryAcceptedEmpty
}

// DiscoveryProgress separates the current worker's outcome from the source
// and authoritative-empty provenance of the installed membership.
type DiscoveryProgress struct {
	Worker, EgressGeneration uint64
	Provider, MemberSource   string
	Refreshing, Changed      bool
	Outcome                  DiscoveryOutcome
	AcceptedAt, FinishedAt   time.Time
	RecoveredAt              time.Time
	EmptyInstalledAt         time.Time
}

func (p *Pool) resetDiscoveryProgress() {
	progress := p.discoveryProgress
	source := progress.MemberSource
	if source == "worker" {
		source = "previous_worker"
	}
	p.discoveryProgress = DiscoveryProgress{MemberSource: source, EmptyInstalledAt: progress.EmptyInstalledAt}
}

func (p *Pool) seedDiscoveryTargets(m discoveryMembership) {
	p.discoveryMu.Lock()
	defer p.discoveryMu.Unlock()
	p.installDiscoveryMembership(m, "preflight", time.Now())
}

func (p *Pool) discoveryInstallCount() uint64 {
	p.discoveryMu.Lock()
	defer p.discoveryMu.Unlock()
	return p.discoveryInstalls
}

// seedUnlessSuperseded installs a preflight result only if nothing else was
// installed since the preflight began.
func (p *Pool) seedUnlessSuperseded(m discoveryMembership, since uint64) {
	p.discoveryMu.Lock()
	defer p.discoveryMu.Unlock()
	if p.discoveryInstalls == since {
		p.installDiscoveryMembership(m, "preflight", time.Now())
	}
}

func (p *Pool) installDiscoveryMembership(m discoveryMembership, source string, at time.Time) bool {
	p.discoveryInstalls++
	changed := p.updateTargets(m.targets)
	p.discoveryProgress.MemberSource = source
	p.discoveryProgress.EmptyInstalledAt = time.Time{}
	if m.authoritativeEmpty {
		p.discoveryProgress.EmptyInstalledAt = at
	}
	return changed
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

func (p *Pool) finishDiscoveryRead(epoch uint64, err error, onError func(string)) bool {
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
			} else if errors.Is(err, errKubernetesDiscoveryPermission) {
				result = DiscoveryPermissionDenied
			}
		}
	}
	progress.Outcome, progress.Refreshing = result, false
	progress.FinishedAt = time.Now()
	progress.RecoveredAt = time.Time{}
	if onError != nil {
		onError(p.name)
	}
	return true
}
