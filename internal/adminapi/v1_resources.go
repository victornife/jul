// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package adminapi

// RouteSelector is ADR 0018's revision-scoped selector: the coordinates that
// name a route within one configuration revision.
//
// It is **not** a durable identity. `listen`, `server_names`, `match_type` and
// `path` are mutable route semantics, so a selector is only meaningful against
// the `base_version` it was read with — which is why every collection that
// carries selectors also carries that version, and why a mutation targeted by
// selector requires it (ADR 0019 §32).
type RouteSelector struct {
	Listen      string   `json:"listen"`
	ServerNames []string `json:"server_names,omitempty"`
	MatchType   string   `json:"match_type"`
	Path        string   `json:"path"`
	// MatchOrdinal disambiguates two locations with the same match type and
	// path across every block with the same listener and raw server-name multiset.
	MatchOrdinal    int    `json:"match_ordinal"`
	SelectorVersion string `json:"selector_version"`
}

// Route is one entry of the routes collection.
//
// Every entry carries the selector; `route_id` is present only for a route that
// has a durable identity. A route without one is **collection-only**: it is not
// addressable at /api/v1/routes/{route_id} under any encoding, and a mutation
// targets it through the selector plus `base_version` (ADR 0019 §4.13).
//
// The booleans report whether a policy is attached, not its content. A client
// that needs the policy reads the configuration; this collection exists to
// answer "what routes exist, in what precedence order, and which of them have a
// durable id".
type Route struct {
	RouteID  string        `json:"route_id,omitempty"`
	Selector RouteSelector `json:"selector"`

	// Action is one of static, proxy, grpc, grpc_transcode, fastcgi, redirect,
	// deny, return.
	Action string `json:"action"`
	// Target is the action's destination where it has one — a proxy target, a
	// redirect location, a document root. It is a configuration value, not a
	// secret, and this operation requires status:read.
	Target string `json:"target,omitempty"`
	// Upstream names the pool this route proxies to, when it names one rather
	// than an address.
	Upstream string   `json:"upstream,omitempty"`
	Methods  []string `json:"methods,omitempty"`

	TLS               bool              `json:"tls"`
	Auth              bool              `json:"auth"`
	RequireClientCert bool              `json:"require_client_cert"`
	Withdrawn         bool              `json:"withdrawn"`
	Cache             bool              `json:"cache"`
	CachePolicy       *RouteCachePolicy `json:"cache_policy,omitempty"`
	RateLimit         bool              `json:"rate_limit"`
	WAF               bool              `json:"waf"`
	Sharing           *RouteSharing     `json:"sharing,omitempty"`
}

// RouteCachePolicy is the optional route-scoped response-cache policy on a
// location ([servers.locations.cache_policy], #623 / CACHE-OPS-03).
type RouteCachePolicy struct {
	DefaultTTL            *string  `json:"default_ttl,omitempty"`
	MaxTTL                *string  `json:"max_ttl,omitempty"`
	StaleWhileRevalidate  *string  `json:"stale_while_revalidate,omitempty"`
	StaleIfError          *string  `json:"stale_if_error,omitempty"`
	BypassCookies         []string `json:"bypass_cookies,omitempty"`
	BypassAnyCookie       bool     `json:"bypass_any_cookie,omitempty"`
	ReloadPolicy          string   `json:"reload_policy,omitempty"`
	EffectiveDefaultTTL   string   `json:"effective_default_ttl,omitempty"`
	EffectiveSWR          string   `json:"effective_stale_while_revalidate,omitempty"`
	EffectiveSIE          string   `json:"effective_stale_if_error,omitempty"`
	EffectiveReloadPolicy string   `json:"effective_reload_policy,omitempty"`
}

// RouteSharing is the optional operator-declared sharing posture on a route
// ([servers.locations.sharing], ADR 0026 Decision 2, spec §4.5).
type RouteSharing struct {
	Mode             string `json:"mode"`
	AudienceLabel    string `json:"audience_label,omitempty"`
	ExternalEnforcer string `json:"external_enforcer,omitempty"`
}

// RoutesResponse is GET /api/v1/routes.
//
// The collection is in **declaration order** — server blocks in configuration
// order, locations within each in configuration order. Never map-iteration
// order, and never sorted by an identifier: ADR 0018 makes declaration order
// part of the routing contract, so a collection that reordered it would
// misrepresent precedence (ADR 0019 §24a).
type RoutesResponse struct {
	APIVersion string `json:"api_version"`
	// BaseVersion is the canonical revision these entries were read from.
	// Selectors are scoped to it, and a mutation targeted by selector must
	// carry it.
	BaseVersion string  `json:"base_version"`
	Routes      []Route `json:"routes"`
}

// RouteResponse is GET /api/v1/routes/{route_id}.
type RouteResponse struct {
	APIVersion  string `json:"api_version"`
	BaseVersion string `json:"base_version"`
	Route       Route  `json:"route"`
}

// UpstreamBackend is one backend of a pool, with its live state.
type UpstreamBackend struct {
	Address string `json:"address"`
	Network string `json:"network"`
	Weight  int    `json:"weight"`
	// State is the runtime eligibility: available, circuit_open,
	// circuit_half_open, health_unhealthy, at_capacity or maintenance. It is
	// empty when the runtime has not reported on this backend.
	State string `json:"state,omitempty"`
	// InFlight is the current request count for this backend.
	InFlight int64 `json:"in_flight"`
	// Backup marks a standby member, selected only when no primary is eligible.
	Backup bool `json:"backup,omitempty"`
}

// Upstream is one configured pool with its live backend state.
type Upstream struct {
	Name     string `json:"name"`
	Strategy string `json:"strategy,omitempty"`
	// Hash is the effective consistent_hash configuration; absent for every
	// other strategy. It is configuration only — never a key or per-key state.
	Hash     *UpstreamHash     `json:"hash,omitempty"`
	Backends []UpstreamBackend `json:"backends"`
	// ServingGroup is primary, standby or none; absent without standby members
	// or before the runtime has reported on the pool.
	ServingGroup string `json:"serving_group,omitempty"`
	// FallbackUpstream is the configured fallback pool name, not dispatch
	// evidence. The live observation is optional.
	FallbackUpstream string            `json:"fallback_upstream,omitempty"`
	Fallback         *UpstreamFallback `json:"fallback,omitempty"`
}

// UpstreamFallback is an observation of the choice for new dispatches. It
// does not prove successful application traffic or bypass capacity limits.
type UpstreamFallback struct {
	Upstream string `json:"upstream"`
	// State is primary, fallback, stabilizing, primary_probe,
	// emergency_primary, or none.
	State             string `json:"state"`
	ObservedAt        string `json:"observed_at"`
	ActivatedAt       string `json:"activated_at,omitempty"`
	PrimaryReadySince string `json:"primary_ready_since,omitempty"`
	// DiscoveryState separates installed membership from the most recent
	// worker outcome. An error never establishes authoritative_empty.
	DiscoveryState   string `json:"discovery_state"`
	DiscoveryOutcome string `json:"discovery_outcome,omitempty"`
}

// UpstreamHash is an upstream's affinity-key policy (ADR 0021).
type UpstreamHash struct {
	// Key is the key source: client_ip, header or cookie.
	Key string `json:"key"`
	// Name is the header or cookie name; empty for client_ip.
	Name string `json:"name,omitempty"`
	// Fallback is the strategy that places a request without a usable key.
	Fallback string `json:"fallback"`
	// Algorithm names the frozen key-to-backend mapping.
	Algorithm string `json:"algorithm"`
	// AppliesTo is "http_and_stream" for client_ip and "http" for header and
	// cookie keys, which raw L4 cannot read.
	AppliesTo string `json:"applies_to"`
}

// UpstreamsResponse is GET /api/v1/upstreams, in configuration order.
type UpstreamsResponse struct {
	APIVersion  string     `json:"api_version"`
	BaseVersion string     `json:"base_version"`
	Upstreams   []Upstream `json:"upstreams"`
}

// UpstreamResponse is GET /api/v1/upstreams/{name}. An upstream is addressed by
// its natural key, which is required and unique by validation; renaming one is
// delete-plus-create (ADR 0019 §5).
type UpstreamResponse struct {
	APIVersion  string   `json:"api_version"`
	BaseVersion string   `json:"base_version"`
	Upstream    Upstream `json:"upstream"`
}

// MemberDrainRequest operates only on published maintenance intent. The
// operation and generation are opaque process-local tokens, not credentials.
type MemberDrainRequest struct {
	Address      string `json:"address"`
	Generation   string `json:"generation"`
	Mode         string `json:"mode"` // observe, force, cancel
	DrainTimeout string `json:"drain_timeout,omitempty"`
	ConfirmForce bool   `json:"confirm_force,omitempty"`
	Operation    string `json:"operation,omitempty"` // cancel target or terminal observation to escalate
}

// MemberDrainStatus carries exact current admission evidence. Absence of the
// status is unknown, not zero. SafeToStop never follows solely from a timeout.
type MemberDrainStatus struct {
	Generation     string `json:"generation"`
	Operation      string `json:"operation,omitempty"`
	Mode           string `json:"mode,omitempty"`
	State          string `json:"state"`
	Inflight       int64  `json:"in_flight"`
	Natural        int64  `json:"natural_completions"`
	Forced         int64  `json:"forced_completions"`
	RemainingMS    *int64 `json:"remaining_ms,omitempty"`
	SafeToStop     bool   `json:"safe_to_stop"`
	ForceSupported bool   `json:"force_supported"`
	Reason         string `json:"reason,omitempty"`
}
