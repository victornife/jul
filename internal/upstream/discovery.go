// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"time"

	"jul/internal/config"
)

// DialFunc matches net.Dialer.DialContext. When non-nil it guards the outbound
// connections of the HTTP-based discoverers (Consul, Kubernetes) against the
// [egress] allow-list. It is an alias so a value from internal/egress passes
// through without this package importing it.
type DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error)

// discoveryTimeout bounds a single resolve call so a hung provider cannot stall
// the refresher.
const discoveryTimeout = 5 * time.Second

// Target is a discovered backend: an address ("host:port") with an optional
// weight (0 means the default weight of 1).
type Target struct {
	Address string
	Weight  int
	// ID is the provider's own identity for this backend — a Kubernetes pod
	// UID or a Consul ServiceID. It is empty for DNS, DNS SRV and static
	// servers, which have nothing to offer beyond the address.
	//
	// It exists because an address is not an identity. Kubernetes reuses pod IPs
	// within seconds, so without it a replacement pod inherits the dead one's
	// failure history and arrives already partway to being taken out of
	// rotation — for failures it never caused.
	ID string
}

// Discoverer resolves the current backend set for a pool from an external
// source (DNS, Consul, Kubernetes). Resolve is called from a single per-pool
// goroutine, so implementations need not be safe for concurrent use.
type Discoverer interface {
	// Resolve returns the current backend targets. Unless the provider has
	// opted into authoritative empty results, errors and empty results both
	// keep the last installed membership.
	Resolve(ctx context.Context) ([]Target, error)
	// Describe returns a short identifier for logs and diagnostics.
	Describe() string
}

type discoveryMembership struct {
	targets            []Target
	authoritativeEmpty bool
}

func (m discoveryMembership) installable() bool {
	return m.authoritativeEmpty || len(m.targets) != 0
}

func resolveDiscovery(ctx context.Context, d Discoverer) (discoveryMembership, error) {
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	targets, err := d.Resolve(ctx)
	if err != nil {
		return discoveryMembership{}, err
	}
	if err := ctx.Err(); err != nil {
		return discoveryMembership{}, err
	}
	m := discoveryMembership{targets: targets}
	if len(targets) == 0 {
		if provider, ok := d.(interface{ acceptsEmptySnapshot() bool }); ok {
			m.authoritativeEmpty = provider.acceptsEmptySnapshot()
		}
	}
	return m, nil
}

// DiscoveryHooks observe a pool's discovery refresher for metrics. Hooks are
// optional. Metric callbacks run under the worker's publication fence and must
// not call back into discovery or the registry.
type DiscoveryHooks struct {
	// OnBackends and OnBackendsHealthy report the newly installed membership.
	OnBackends        func(pool string, n int)
	OnBackendsHealthy func(pool string, n int)
	// OnError is called after a failed or non-authoritative empty resolve.
	OnError func(pool string)
	// Now overrides the accepted-result timestamp in deterministic tests.
	Now func() time.Time
}

// loggingDiscoverer lets a Discoverer accept a logger for detailed diagnostics.
// It is optional; only the Kubernetes discoverer implements it today.
type loggingDiscoverer interface {
	SetLogger(*slog.Logger)
}

// discoveryEnabled reports whether a discovery config selects a dynamic provider
// (as opposed to the static Servers list).
func discoveryEnabled(d *config.DiscoveryConfig) bool {
	if d == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(d.Type)) {
	case "", "static":
		return false
	default:
		return true
	}
}

// discoveryUsesEgress reports whether the provider owns an HTTP client guarded
// by Boundary C. DNS and DNS-SRV use the system resolver and must not churn
// merely because the auxiliary HTTP egress policy changed.
func discoveryUsesEgress(d *config.DiscoveryConfig) bool {
	if d == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(d.Type)) {
	case "consul", "kubernetes":
		return true
	default:
		return false
	}
}

// newDiscoverer builds the Discoverer for a discovery config. The "consul" and
// "kubernetes" providers are compiled only into builds with the matching build
// tag; other builds return a clear error here, failing the startup or reload
// that referenced them — the same model as other gated features. A non-nil dial
// guards the Consul/Kubernetes HTTP clients with the egress allow-list.
func newDiscoverer(cfg config.DiscoveryConfig, dial DialFunc) (Discoverer, error) {
	switch strings.ToLower(strings.TrimSpace(cfg.Type)) {
	case "dns":
		return newDNSDiscoverer(cfg)
	case "dns_srv":
		return newDNSSRVDiscoverer(cfg)
	case "consul":
		return newConsulDiscoverer(cfg, dial)
	case "kubernetes":
		return newKubernetesDiscoverer(cfg, dial)
	default:
		return nil, fmt.Errorf("unknown discovery type %q", cfg.Type)
	}
}

// StartDiscovery installs one discovery-worker generation. Installing a new
// generation cancels and fences the previous one without closing the backend
// pool. That distinction is required by #94: policy B must stop policy-A
// Consul/Kubernetes refreshes at Publish while old handler work may still use
// the same pool until it drains. A stale resolve result is ignored even if its
// provider returns after cancellation.
func (p *Pool) StartDiscovery(d Discoverer, refresh time.Duration, hooks DiscoveryHooks, log *slog.Logger) {
	p.startDiscovery(d, refresh, hooks, log, "", 0)
}

func (p *Pool) startDiscovery(d Discoverer, refresh time.Duration, hooks DiscoveryHooks, log *slog.Logger, provider string, egressGeneration uint64) {
	if refresh <= 0 {
		refresh = 30 * time.Second
	}
	if log != nil {
		log.Warn("starting discovery refresher", "upstream", p.name, "discoverer", d.Describe(), "refresh", refresh.String())
	}
	if ld, ok := d.(loggingDiscoverer); ok && log != nil {
		ld.SetLogger(log)
	}
	workerCtx, epoch := p.beginDiscoveryGeneration(provider, egressGeneration)
	go func() {
		defer closeDiscoverer(d)
		p.refreshOnce(workerCtx, epoch, d, hooks, log)
		timer := time.NewTimer(jitter(refresh))
		defer timer.Stop()
		for {
			select {
			case <-workerCtx.Done():
				if log != nil {
					log.Warn("stopping discovery refresher", "upstream", p.name)
				}
				return
			case <-p.Done():
				return
			case <-timer.C:
				p.refreshOnce(workerCtx, epoch, d, hooks, log)
				timer.Reset(refresh)
			}
		}
	}()
}

// refreshOnce performs a single resolve and applies it via UpdateBackends, which
// preserves the runtime state (in-flight count, passive cooldown) of surviving
// backends. Errors and non-authoritative empty results skip the update.
func (p *Pool) refreshOnce(workerCtx context.Context, epoch uint64, d Discoverer, hooks DiscoveryHooks, log *slog.Logger) {
	if !p.startDiscoveryRead(epoch) {
		return
	}
	if log != nil {
		log.Warn("discovery refresh starting", "upstream", p.name, "discoverer", d.Describe())
	}
	membership, err := resolveDiscovery(workerCtx, d)
	// A policy-generation change may cancel an in-flight provider request. Even
	// if the provider ignores cancellation and returns later, its A-generation
	// result must never overwrite the B-generation backend view.
	if !p.discoveryGenerationCurrent(epoch) {
		return
	}
	if log != nil {
		log.Warn("discovery refresh completed", "upstream", p.name, "targets", len(membership.targets), "error", err)
	}
	if err != nil {
		if !p.finishDiscoveryRead(epoch, err, hooks.OnError) {
			return
		}
		if log != nil {
			log.Warn("discovery resolve failed; keeping last-good backends",
				"upstream", p.name, "discoverer", d.Describe(), "error", err)
		}
		return
	}
	if !membership.installable() {
		if !p.finishDiscoveryRead(epoch, nil, hooks.OnError) {
			return
		}
		if log != nil {
			log.Warn("discovery returned no targets; keeping last-good backends",
				"upstream", p.name, "discoverer", d.Describe())
		}
		return
	}

	acceptedAt := time.Now()
	if hooks.Now != nil {
		acceptedAt = hooks.Now()
	}
	if p.applyDiscoveryTargets(epoch, membership, acceptedAt, hooks) && membership.authoritativeEmpty && log != nil {
		log.Info("discovery installed authoritative empty membership", "upstream", p.name, "discoverer", d.Describe())
	}
}

// targetsToServers converts discovered targets to upstream server configs,
// normalizing weights to at least 1.
func closeDiscoverer(d Discoverer) {
	if closer, ok := d.(io.Closer); ok {
		_ = closer.Close()
	}
}

func targetsToServers(targets []Target) []config.UpstreamServer {
	out := make([]config.UpstreamServer, 0, len(targets))
	for _, t := range targets {
		w := t.Weight
		if w < 1 {
			w = 1
		}
		out = append(out, config.UpstreamServer{Address: t.Address, Weight: w})
	}
	return out
}
