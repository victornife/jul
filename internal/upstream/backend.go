// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

// Package upstream implements named backend pools with pluggable load
// balancing and passive health checking for the reverse proxy.
package upstream

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"jul/internal/affinity"
)

// Backend networks. A backend is reached over TCP or over a unix domain socket;
// the network is part of its identity because the same string can name either.
const (
	NetworkTCP  = "tcp"
	NetworkUnix = "unix"
)

// ParseSocketAddress interprets a backend target that may name a unix socket:
//
//	unix:/run/php/php-fpm.sock   -> ("unix", "/run/php/php-fpm.sock")
//	tcp://127.0.0.1:9000         -> ("tcp",  "127.0.0.1:9000")
//	127.0.0.1:9000               -> ("tcp",  "127.0.0.1:9000")
//
// It is exported because FastCGI and uWSGI targets, upstream server addresses
// and health probes must all agree on what an address means; a second parser
// would be a second answer.
func ParseSocketAddress(pass string) (network, address string) {
	switch {
	case strings.HasPrefix(pass, "unix:"):
		return NetworkUnix, strings.TrimPrefix(pass, "unix:")
	case strings.HasPrefix(pass, "tcp://"):
		return NetworkTCP, strings.TrimPrefix(pass, "tcp://")
	default:
		return NetworkTCP, pass
	}
}

// UnixLabelHash is the opaque digest that stands in for a unix socket path
// wherever a backend is named, so the path never becomes an HTTP authority,
// trace attribute, metric label or log field.
func UnixLabelHash(id BackendIdentity) string {
	sum := sha256.Sum256([]byte(id.Scheme + "\x00" + id.Network + "\x00" + id.Address))
	return hex.EncodeToString(sum[:8])
}

// AttemptLabel is the bounded label the proxy records for an attempt against
// a backend: host:port for TCP and an opaque unix:<hash> for a unix socket.
func AttemptLabel(id BackendIdentity) string {
	if id.Network == NetworkUnix {
		return "unix:" + UnixLabelHash(id)
	}
	return id.Address
}

// ServerLabel is AttemptLabel for a configured server address under the
// proxy_pass scheme, so a reader of the configuration can name the same
// backend the proxy records.
func ServerLabel(rawAddress, scheme string) string {
	network, address := ParseSocketAddress(rawAddress)
	return AttemptLabel(BackendIdentity{Scheme: scheme, Network: network, Address: address})
}

// BackendIdentity is a stable identity for a backend that survives discovery
// churn and config reloads. It is used by the proxy retry loop to exclude
// already-attempted backends without depending on *Backend pointer identity
// (R9-08).
//
// It carries Network because this identity concerns *dialing*: two entries that
// differ only by network are two different places to connect.
type BackendIdentity struct {
	Scheme  string
	Network string
	Address string
}

// Backend is a single server within a pool, carrying its address, weight, and
// runtime state (in-flight requests and passive health).
type Backend struct {
	Address string
	// Network is "tcp" or "unix", derived from the address form.
	Network string
	// URL is the dial target for HTTP-shaped backends. It is nil for a unix
	// socket, which has no meaningful URL, so consumers use Scheme(), Network
	// and Address rather than reaching through it.
	URL *url.URL

	// scheme is stored rather than read back from URL, because a unix backend
	// has no URL to read it from.
	scheme string

	// id is the provider's logical identity (Kubernetes pod UID, Consul
	// ServiceID), empty when the provider has none. It is the reuse key across
	// a discovery refresh, so per-backend state follows the workload rather than
	// the address it happens to hold.
	id string

	// weight is atomic so a discovery weight change is applied in place. Reusing
	// the backend across that change is the point: the reuse key is logical ID,
	// network and address (scheme is fixed by the owning pool), so retuning a
	// weight no longer resets in-flight accounting or the breaker, which is the
	// moment an operator is most likely to be watching them.
	weight atomic.Int64

	inflight atomic.Int64

	// circuit owns every reason this backend might be out of rotation for
	// failure. It replaces the fails/downUntil pair: those two words could be
	// read independently, so "cooldown elapsed" was a property each concurrent
	// request evaluated for itself and every one of them answered yes at the
	// same instant, sending a recovering backend the full production load.
	circuit *circuit

	// activeHealthy is the verdict of the active health checker (Y1-05). It is
	// true unless an active checker has taken the backend out of rotation after
	// consecutive failed probes. Backends without active checks stay true for
	// their whole lifetime. It composes with the passive cooldown in available.
	activeHealthy atomic.Bool
	lastProbe     atomic.Pointer[probeObservation]

	// affinityID and affinitySum are the backend's rendezvous_v1 identity and
	// its hash, fixed at construction because network and address are.
	affinityID  string
	affinitySum uint64

	// maintenance is published operator intent: no new selection may use this
	// backend. It lives on the shared Backend so every handler generation,
	// including frozen snapshots, observes it.
	maintenance atomic.Bool

	// Runtime-only ownership; never serialized or armed from configuration.
	drainMu                sync.Mutex
	drainGeneration        string
	drainAttempts          map[*drainAttempt]struct{}
	drainForcing           bool
	drainForced            int64
	drainGrace, drainBound time.Time
	drainZeroAt            time.Time

	// backup marks a standby member, selected only when no primary is eligible.
	// Like maintenance it is shared by every generation that holds the backend.
	backup atomic.Bool
}

// Maintenance reports whether the operator has withdrawn this backend.
func (b *Backend) Maintenance() bool { return b.maintenance.Load() }

// Backup reports whether this backend is a standby member.
func (b *Backend) Backup() bool { return b.backup.Load() }

// Serving groups reported for a pool that declares standby members.
const (
	ServingPrimary = "primary"
	ServingStandby = "standby"
	ServingNone    = "none"
)

// ServingGroup reports which group new selections draw from, or "" when no
// member is a standby. Capacity is deliberately ignored: saturated primaries
// keep serving rather than spilling to standby.
func ServingGroup(backends []*Backend) string {
	var hasBackup, standbyUsable bool
	now := time.Now().UnixNano()
	for _, b := range backends {
		if !b.backup.Load() {
			continue
		}
		hasBackup = true
		standbyUsable = standbyUsable || b.available(now)
	}
	switch {
	case !hasBackup:
		return ""
	case slices.ContainsFunc(backends, func(b *Backend) bool { return !b.backup.Load() && b.available(now) }):
		return ServingPrimary
	case standbyUsable:
		return ServingStandby
	default:
		return ServingNone
	}
}

// affinityCandidate is this backend as rendezvous ranking sees it. Weight is
// read live because a discovery weight change is applied in place.
func (b *Backend) affinityCandidate() affinity.Candidate {
	return affinity.Candidate{Identity: b.affinityID, Sum: b.affinitySum, Weight: b.Weight()}
}

// Scheme returns the backend's scheme: "http", "https", or empty for a non-HTTP
// backend such as a FastCGI or uWSGI socket.
func (b *Backend) Scheme() string { return b.scheme }

// Weight returns the backend's load-balancing weight.
func (b *Backend) Weight() int { return int(b.weight.Load()) }

// setWeight applies a new weight in place.
func (b *Backend) setWeight(w int) { b.weight.Store(int64(w)) }

// LogicalID returns the provider's identity for this backend, or "" when the
// provider has none.
//
// It is deliberately not part of BackendIdentity: that identity answers "where
// do I dial", and two workloads at one address are still one place to connect.
// This one answers "whose state is this", which is a different question with a
// different answer.
func (b *Backend) LogicalID() string { return b.id }

// Identity returns the stable (scheme, network, address) identity of this
// backend.
func (b *Backend) Identity() BackendIdentity {
	return BackendIdentity{Scheme: b.scheme, Network: b.Network, Address: b.Address}
}

// available reports whether the backend could receive traffic now, without
// claiming anything.
//
// It is deliberately non-consuming. Selection filters candidates and then the
// balancer chooses one; claiming a half-open probe slot here would spend the
// allowance on backends the balancer then discards, so the bound would be met
// on paper while the backend received nothing.
//
// Active health outranks circuit state in both directions: a backend the active
// checker has ejected is unavailable whatever the circuit thinks, because an
// out-of-band prover of liveness saying "no" is more authoritative than traffic
// that has not been tried yet. It also suppresses probing, which is the point —
// otherwise Jul would probe with real user requests a backend it already knows
// is down.
func (b *Backend) available(int64) bool {
	return b.healthEligible() && b.circuit.eligible()
}

func (b *Backend) healthEligible() bool {
	return !b.maintenance.Load() && b.activeHealthy.Load()
}

func (b *Backend) dispatchEligible(notifications *[]func()) bool {
	return b.healthEligible() && b.circuit.sampleEligibility(true, notifications)
}

// admit claims the right to send one request to this backend, returning the
// generation that authorised it. An invalid Attempt means the circuit refused,
// which happens when the probe allowance was taken between the filter and here.
func (b *Backend) admit() (Attempt, bool) {
	return b.admitWithNotifications(nil)
}

func (b *Backend) admitWithNotifications(notifications *[]func()) (Attempt, bool) {
	if b.maintenance.Load() || !b.activeHealthy.Load() {
		return Attempt{}, false
	}
	adm, notify := b.circuit.admitQuiet()
	if notify != nil {
		if notifications == nil {
			notify()
		} else {
			*notifications = append(*notifications, notify)
		}
	}
	if !adm.ok() {
		return Attempt{}, false
	}
	return Attempt{Backend: b, adm: adm}, true
}

// State reports why this backend can or cannot take traffic. Maintenance
// outranks active health, which outranks circuit state; capacity is evaluated
// by the caller that knows the per-backend limit.
func (b *Backend) State() BackendState {
	if b.maintenance.Load() {
		return StateMaintenance
	}
	if !b.activeHealthy.Load() {
		return StateHealthUnhealthy
	}
	return b.circuit.state()
}

// CircuitStatus reports the backend's circuit in full for the admin API.
//
// Active health is applied here the same way State does, so the two can never
// disagree: a backend ejected by a health check reads health_unhealthy even
// when its circuit happens to be closed, because that is the condition keeping
// it out of rotation. The circuit's own counters are still reported, since an
// operator restoring a health check needs to know what it will find underneath.
func (b *Backend) CircuitStatus() CircuitStatus {
	st := b.circuit.status()
	if b.maintenance.Load() {
		st.State = StateMaintenance
		st.OpenUntil = time.Time{}
		st.ProbesRemaining = 0
	} else if !b.activeHealthy.Load() {
		st.State = StateHealthUnhealthy
		st.OpenUntil = time.Time{}
		st.ProbesRemaining = 0
	}
	return st
}

// ActiveHealthy reports the active health checker's verdict alone, without the
// circuit state that available() also weighs.
func (b *Backend) ActiveHealthy() bool { return b.activeHealthy.Load() }

// setActiveHealthy records the active health checker's verdict for this backend.
func (b *Backend) setActiveHealthy(healthy bool) { b.activeHealthy.Store(healthy) }

// tryAcquire linearizes actual admission with maintenance publication; no
// provisional rejected admission can perturb the withdrawn member's deadline.
func (b *Backend) tryAcquire() bool {
	b.drainMu.Lock()
	defer b.drainMu.Unlock()
	if b.Maintenance() {
		return false
	}
	b.acquire()
	return true
}
func (b *Backend) acquire() { b.inflight.Add(1) }

// Release decrements the backend's in-flight counter. It is exported so build-
// time snapshot consumers (e.g. gRPC reflection) can balance the acquire made
// by PoolSnapshot.Pick.
func (b *Backend) Release() {
	b.drainMu.Lock()
	defer b.drainMu.Unlock()
	b.releaseLocked()
}

func (b *Backend) releaseLocked() {
	if b.inflight.Add(-1) == 0 && b.Maintenance() {
		b.drainZeroAt = time.Now()
	}
}

// Inflight returns the current number of in-flight requests.
func (b *Backend) Inflight() int64 { return b.inflight.Load() }

// FailCount returns the current number of consecutive failures recorded for
// this backend. It resets to zero when the circuit records a success or
// changes state.
func (b *Backend) FailCount() int32 { return b.circuit.fails.Load() }

// Available reports whether the backend may currently receive traffic,
// combining the active health verdict with passive cooldown. It is exported for
// operational inspection (the admin console upstream panel).
func (b *Backend) Available() bool { return b.available(time.Now().UnixNano()) }
