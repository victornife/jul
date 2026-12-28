// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

// This file holds the finder/locator functions and config-mutation helpers used
// by applyPatch (patch.go). They are pure helpers: they take a *config.Config
// and return a targeted pointer or mutate a targeted sub-struct, but they own no
// server state. Keeping them here lets patch.go stay focused on operation
// dispatch; keeping them in the admin package (rather than a sub-package) avoids
// circular imports since they reference both config types and patch_types.go DTOs.

import (
	"fmt"
	"strings"

	"jul/internal/config"
)

// applyServerLimits sets the per-server limit/timeout fields on the server block
// addressed by Listen. Only non-empty fields in req.Limits are applied, so the
// edit is sparse; each value is parsed through its config type so a malformed
// size/duration is rejected (without mutating) rather than silently dropped.
func applyServerLimits(c *config.Config, req patchRequest) (string, error) {
	if req.Limits == nil {
		return "", fmt.Errorf("server_set_limits: limits payload is required")
	}
	srv, err := findServerTarget(c, req.Listen, req.ServerNames)
	if err != nil {
		return "", err
	}
	applied := make([]string, 0, 6)
	setSize := func(name, val string, dst *config.Size) error {
		if strings.TrimSpace(val) == "" {
			return nil
		}
		var s config.Size
		if err := s.UnmarshalText([]byte(val)); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		*dst = s
		applied = append(applied, fmt.Sprintf("%s=%s", name, val))
		return nil
	}
	setDur := func(name, val string, dst *config.Duration) error {
		if strings.TrimSpace(val) == "" {
			return nil
		}
		var d config.Duration
		if err := d.UnmarshalText([]byte(val)); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		*dst = d
		applied = append(applied, fmt.Sprintf("%s=%s", name, val))
		return nil
	}
	if err := setSize("client_max_body_size", req.Limits.ClientMaxBodySize, &srv.ClientMaxBodySize); err != nil {
		return "", err
	}
	if err := setDur("read_header_timeout", req.Limits.ReadHeaderTimeout, &srv.ReadHeaderTimeout); err != nil {
		return "", err
	}
	if err := setDur("read_timeout", req.Limits.ReadTimeout, &srv.ReadTimeout); err != nil {
		return "", err
	}
	if err := setDur("write_timeout", req.Limits.WriteTimeout, &srv.WriteTimeout); err != nil {
		return "", err
	}
	if err := setDur("idle_timeout", req.Limits.IdleTimeout, &srv.IdleTimeout); err != nil {
		return "", err
	}
	if err := setSize("max_header_bytes", req.Limits.MaxHeaderBytes, &srv.MaxHeaderBytes); err != nil {
		return "", err
	}
	if len(applied) == 0 {
		return "", fmt.Errorf("server_set_limits: no limit fields provided")
	}
	return fmt.Sprintf("server %s limits updated (%s)", req.Listen, strings.Join(applied, ", ")), nil
}

// findServerTarget resolves a server-level structured operation without
// guessing between virtual hosts that share a listener. A non-nil serverNames
// slice means the client supplied the field, including an explicitly empty
// slice for a catch-all vhost. A nil slice is the legacy listen-only contract:
// it remains compatible only when exactly one block uses that listener.
func findServerTarget(c *config.Config, listen string, serverNames []string) (*config.ServerConfig, error) {
	if serverNames != nil {
		return findServerByNames(c, listen, serverNames)
	}
	if strings.TrimSpace(listen) == "" {
		return nil, fmt.Errorf("server target requires a listen address")
	}
	var found *config.ServerConfig
	matches := 0
	for i := range c.Servers {
		if c.Servers[i].Listen == listen {
			found = &c.Servers[i]
			matches++
		}
	}
	switch {
	case matches == 0:
		return nil, fmt.Errorf("no server found for listen %q", listen)
	case matches > 1:
		return nil, fmt.Errorf("server target is ambiguous: %d blocks share listen %q; include server_names", matches, listen)
	default:
		return found, nil
	}
}

// findServerByNames returns the single server block bound to listen whose
// server_names set equals serverNames, so route_rename targets exactly one
// virtual host even when several blocks share a listen. An ambiguous or missing
// target is rejected rather than guessed (the console sends the current names
// from the route projection).
func findServerByNames(c *config.Config, listen string, serverNames []string) (*config.ServerConfig, error) {
	if strings.TrimSpace(listen) == "" {
		return nil, fmt.Errorf("server target requires a listen address")
	}
	var found *config.ServerConfig
	matches := 0
	for i := range c.Servers {
		srv := &c.Servers[i]
		if srv.Listen == listen && stringSetsEqual(srv.ServerNames, serverNames) {
			found = srv
			matches++
		}
	}
	switch {
	case matches == 0:
		return nil, fmt.Errorf("no server found for listen %q names %v", listen, serverNames)
	case matches > 1:
		return nil, fmt.Errorf("server target is ambiguous: %d blocks match listen %q names %v", matches, listen, serverNames)
	default:
		return found, nil
	}
}

// findServerIndex resolves the same unique listen + ServerNames coordinates as
// findServerByNames but returns the slice index, which server_remove needs to
// delete the block. Ambiguous or missing targets are rejected rather than
// guessed, matching the finder used by in-place edits.
func findServerIndex(c *config.Config, listen string, serverNames []string) (int, error) {
	if strings.TrimSpace(listen) == "" {
		return -1, fmt.Errorf("server target requires a listen address")
	}
	idx, matches := -1, 0
	for i := range c.Servers {
		if c.Servers[i].Listen == listen && stringSetsEqual(c.Servers[i].ServerNames, serverNames) {
			idx = i
			matches++
		}
	}
	switch {
	case matches == 0:
		return -1, fmt.Errorf("no server found for listen %q names %v", listen, serverNames)
	case matches > 1:
		return -1, fmt.Errorf("server target is ambiguous: %d blocks match listen %q names %v", matches, listen, serverNames)
	default:
		return idx, nil
	}
}

// serverNamesTaken reports whether a server block other than self on the same
// listen already serves the given host-names set, so a rename never produces
// two indistinguishable virtual hosts.
func serverNamesTaken(c *config.Config, listen string, names []string, self *config.ServerConfig) bool {
	for i := range c.Servers {
		srv := &c.Servers[i]
		if srv == self {
			continue
		}
		if srv.Listen == listen && stringSetsEqual(srv.ServerNames, names) {
			return true
		}
	}
	return false
}

// namesLabel renders a server_names set for an audit summary, or "(any host)"
// for the catch-all block that has no names.
func namesLabel(names []string) string {
	if len(names) == 0 {
		return "(any host)"
	}
	return strings.Join(names, ", ")
}

// buildLocationAuth converts the guided auth payload into a *config.AuthConfig
// for exactly one method, mirroring the route-creation form. It returns a short
// human label for the audit summary, and rejects a method whose required fields
// are missing rather than persisting an inert auth block.
// routeTarget is the addressing tuple a typed patch resolves a route with.
//
// The four coordinates were unique until ADR 0018 gave a location predicates:
// the whole point of method and header predicates is that two locations can now
// legitimately share a listen, host set, match type and path. Ordinal is the
// additive extension that keeps such a target addressable.
type routeTarget struct {
	Listen      string
	ServerNames []string
	MatchType   string
	Path        string
	// Ordinal is the optional 0-based index among the locations sharing the
	// other four coordinates, in declaration order. Omitted means "there must be
	// exactly one", which is the pre-ADR-0018 behaviour, so every existing
	// client and every existing payload keeps working unchanged.
	//
	// It is a revision-relative selector and explicitly not an identity: it is
	// never persisted, never exported as a resource name, and never used to
	// correlate a route across revisions. Inserting a same-path route above the
	// target shifts every later ordinal, which is why a patch carrying one is
	// bound to a base_version (ADR 0018 §14).
	Ordinal         *int
	SelectorVersion string
}

// locationTarget builds the target a patch operation addresses.
func (r patchRequest) locationTarget() routeTarget {
	return routeTarget{
		Listen:          r.Listen,
		ServerNames:     r.ServerNames,
		MatchType:       r.MatchType,
		Path:            r.Path,
		Ordinal:         r.MatchOrdinal,
		SelectorVersion: r.SelectorVersion,
	}
}

// findLocation returns a pointer to the single location the target identifies,
// so a mutation updates exactly the intended route in place.
//
// Matching on listen + path alone (the earliest behavior) could silently target
// the wrong virtual host when several server blocks share a listen, or the
// wrong location when a path repeats under different match types. The console
// always sends the full coordinates from the route projection. Without an
// ordinal a target that resolves to more than one location is still rejected
// rather than guessed.
func findLocation(c *config.Config, t routeTarget) (*config.LocationConfig, error) {
	srvIdx, locIdx, err := findLocationIndex(c, t)
	if err != nil {
		return nil, err
	}
	return &c.Servers[srvIdx].Locations[locIdx], nil
}

// findLocationIndex resolves the same target as findLocation but returns the
// enclosing server index and the location index, which location_remove needs to
// splice the location out of its server's slice.
func findLocationIndex(c *config.Config, t routeTarget) (int, int, error) {
	if t.SelectorVersion != "" && t.SelectorVersion != routeSelectorVersion {
		return -1, -1, fmt.Errorf("unsupported selector_version %q; fetch a fresh route projection", t.SelectorVersion)
	}
	if strings.TrimSpace(t.Listen) == "" || strings.TrimSpace(t.Path) == "" {
		return -1, -1, fmt.Errorf("route target requires both listen and path")
	}
	type coordinate struct{ srv, loc int }
	var matches []coordinate
	for i := range c.Servers {
		srv := &c.Servers[i]
		if srv.Listen != t.Listen || !stringSetsEqual(srv.ServerNames, t.ServerNames) {
			continue
		}
		for j := range srv.Locations {
			if srv.Locations[j].Match.Path == t.Path && srv.Locations[j].Match.Type == t.MatchType {
				matches = append(matches, coordinate{i, j})
			}
		}
	}
	if len(matches) == 0 {
		return -1, -1, fmt.Errorf("no route found for listen %q names %v match %q path %q", t.Listen, t.ServerNames, t.MatchType, t.Path)
	}
	if t.Ordinal == nil {
		if len(matches) > 1 {
			return -1, -1, fmt.Errorf("route target is ambiguous: %d locations match listen %q names %v match %q path %q; send match_ordinal with a base_version to choose one",
				len(matches), t.Listen, t.ServerNames, t.MatchType, t.Path)
		}
		return matches[0].srv, matches[0].loc, nil
	}
	ordinal := *t.Ordinal
	if ordinal < 0 || ordinal >= len(matches) {
		return -1, -1, fmt.Errorf("match_ordinal %d is out of range: %d location(s) match listen %q names %v match %q path %q",
			ordinal, len(matches), t.Listen, t.ServerNames, t.MatchType, t.Path)
	}
	if t.SelectorVersion == "" && matches[0].srv != matches[len(matches)-1].srv {
		return -1, -1, fmt.Errorf("cross-block route target requires selector_version %q; refresh the Console or fetch a fresh route projection and echo its selector", routeSelectorVersion)
	}
	return matches[ordinal].srv, matches[ordinal].loc, nil
}

// findLocationByRouteID locates a single location by its literal route_id.
func findLocationByRouteID(c *config.Config, id string) (*config.ServerConfig, *config.LocationConfig, error) {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return nil, nil, fmt.Errorf("route_id is required")
	}
	var foundSrv *config.ServerConfig
	var foundLoc *config.LocationConfig
	matches := 0
	for i := range c.Servers {
		for j := range c.Servers[i].Locations {
			loc := &c.Servers[i].Locations[j]
			if loc.RouteID != nil && *loc.RouteID == trimmed && !config.ContainsSecretRef(*loc.RouteID) {
				foundSrv = &c.Servers[i]
				foundLoc = loc
				matches++
			}
		}
	}
	switch {
	case matches == 0:
		return nil, nil, fmt.Errorf("no route found with route_id %q", trimmed)
	case matches > 1:
		return nil, nil, fmt.Errorf("route target is ambiguous: %d locations carry route_id %q", matches, trimmed)
	default:
		return foundSrv, foundLoc, nil
	}
}

func resolveLocationForSharingPatch(c *config.Config, req patchRequest) (*config.ServerConfig, *config.LocationConfig, error) {
	var srv *config.ServerConfig
	var loc *config.LocationConfig
	switch {
	case strings.TrimSpace(req.Listen) != "" || strings.TrimSpace(req.Path) != "":
		srvIdx, locIdx, err := findLocationIndex(c, req.locationTarget())
		if err != nil {
			return nil, nil, err
		}
		srv = &c.Servers[srvIdx]
		loc = &srv.Locations[locIdx]
		if req.RouteID != nil && strings.TrimSpace(*req.RouteID) != "" {
			if loc.RouteID == nil || *loc.RouteID != strings.TrimSpace(*req.RouteID) {
				return nil, nil, fmt.Errorf("%s: target route does not match route_id %q", req.Op, strings.TrimSpace(*req.RouteID))
			}
		}
	case req.RouteID != nil && strings.TrimSpace(*req.RouteID) != "":
		var err error
		srv, loc, err = findLocationByRouteID(c, *req.RouteID)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", req.Op, err)
		}
	default:
		return nil, nil, fmt.Errorf("%s: route target requires route_id or listen and path", req.Op)
	}
	if loc.RouteID == nil || strings.TrimSpace(*loc.RouteID) == "" || config.ContainsSecretRef(*loc.RouteID) {
		return nil, nil, fmt.Errorf("%s: route %s%s has no literal route_id; add route_id via raw TOML first (editing never mints a route_id)", req.Op, srv.Listen, loc.Match.Path)
	}
	return srv, loc, nil
}

func applyLocationSharingSet(c *config.Config, req patchRequest) (string, error) {
	srv, loc, err := resolveLocationForSharingPatch(c, req)
	if err != nil {
		return "", err
	}
	if req.Sharing == nil {
		loc.Sharing = nil
		return fmt.Sprintf("route %s%s sharing intent cleared", srv.Listen, loc.Match.Path), nil
	}
	mode := strings.TrimSpace(req.Sharing.Mode)
	if mode == "" {
		return "", fmt.Errorf("location_set_sharing: mode is required (want preview | private_network | restricted | public)")
	}
	if !config.ValidSharingMode(mode) {
		return "", fmt.Errorf("location_set_sharing: invalid mode %q (want preview | private_network | restricted | public)", mode)
	}
	sh := &config.SharingConfig{Mode: mode}
	if req.Sharing.AudienceLabel != nil {
		lbl := *req.Sharing.AudienceLabel
		sh.AudienceLabel = &lbl
	}
	if req.Sharing.ExternalEnforcer != nil {
		enf := *req.Sharing.ExternalEnforcer
		sh.ExternalEnforcer = &enf
	}
	loc.Sharing = sh
	return fmt.Sprintf("route %s%s sharing intent set to %s", srv.Listen, loc.Match.Path, mode), nil
}

func applyLocationSharingClear(c *config.Config, req patchRequest) (string, error) {
	srv, loc, err := resolveLocationForSharingPatch(c, req)
	if err != nil {
		return "", err
	}
	loc.Sharing = nil
	return fmt.Sprintf("route %s%s sharing intent cleared", srv.Listen, loc.Match.Path), nil
}

func (r patchRequest) usesPositionalCoordinates() bool {
	if r.MatchOrdinal != nil || r.ServerIndex != nil || r.LocationIndex != nil {
		return true
	}
	if rs := r.RouteSelector; rs != nil {
		return rs.MatchOrdinal != nil || rs.ServerIndex != nil || rs.LocationIndex != nil
	}
	return false
}

func resolveLocationMutationTarget(c *config.Config, req patchRequest) (*config.ServerConfig, *config.LocationConfig, error) {
	srvIdxPtr := req.ServerIndex
	locIdxPtr := req.LocationIndex
	listen := req.Listen
	serverNames := req.ServerNames
	matchType := req.MatchType
	path := req.Path
	ordinal := req.MatchOrdinal
	selectorVer := req.SelectorVersion
	routeIDPtr := req.RouteID

	if rs := req.RouteSelector; rs != nil {
		if srvIdxPtr == nil {
			srvIdxPtr = rs.ServerIndex
		}
		if locIdxPtr == nil {
			locIdxPtr = rs.LocationIndex
		}
		if strings.TrimSpace(listen) == "" {
			listen = rs.Listen
		}
		if len(serverNames) == 0 {
			serverNames = rs.ServerNames
		}
		if strings.TrimSpace(matchType) == "" {
			matchType = rs.MatchType
		}
		if strings.TrimSpace(path) == "" {
			path = rs.Path
		}
		if ordinal == nil {
			ordinal = rs.MatchOrdinal
		}
		if selectorVer == "" {
			selectorVer = rs.SelectorVersion
		}
		if routeIDPtr == nil {
			routeIDPtr = rs.RouteID
		}
	}

	var srv *config.ServerConfig
	var loc *config.LocationConfig
	switch {
	case srvIdxPtr != nil || locIdxPtr != nil:
		if srvIdxPtr == nil || locIdxPtr == nil {
			return nil, nil, fmt.Errorf("%s: server_index and location_index must be provided together", req.Op)
		}
		si, li := *srvIdxPtr, *locIdxPtr
		if c == nil || si < 0 || si >= len(c.Servers) {
			return nil, nil, fmt.Errorf("%s: server_index %d out of range", req.Op, si)
		}
		if li < 0 || li >= len(c.Servers[si].Locations) {
			return nil, nil, fmt.Errorf("%s: location_index %d out of range on servers[%d]", req.Op, li, si)
		}
		srv = &c.Servers[si]
		loc = &srv.Locations[li]
		if strings.TrimSpace(listen) != "" || strings.TrimSpace(path) != "" || ordinal != nil {
			textSI, textLI, err := findLocationIndex(c, routeTarget{
				Listen: listen, ServerNames: serverNames, MatchType: matchType, Path: path,
				Ordinal: ordinal, SelectorVersion: selectorVer,
			})
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", req.Op, err)
			}
			if textSI != si || textLI != li {
				return nil, nil, fmt.Errorf("%s: positional and textual selectors identify different routes", req.Op)
			}
		}
	case strings.TrimSpace(listen) != "" || strings.TrimSpace(path) != "":
		target := routeTarget{
			Listen:          listen,
			ServerNames:     serverNames,
			MatchType:       matchType,
			Path:            path,
			Ordinal:         ordinal,
			SelectorVersion: selectorVer,
		}
		srvIdx, locIdx, err := findLocationIndex(c, target)
		if err != nil {
			return nil, nil, err
		}
		srv = &c.Servers[srvIdx]
		loc = &srv.Locations[locIdx]
	case routeIDPtr != nil && strings.TrimSpace(*routeIDPtr) != "":
		var err error
		srv, loc, err = findLocationByRouteID(c, *routeIDPtr)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", req.Op, err)
		}
	default:
		return nil, nil, fmt.Errorf("%s: route target requires route_id, route_selector, server_index + location_index, or listen and path", req.Op)
	}

	if routeIDPtr != nil && strings.TrimSpace(*routeIDPtr) != "" {
		if loc.RouteID == nil || *loc.RouteID != strings.TrimSpace(*routeIDPtr) {
			return nil, nil, fmt.Errorf("%s: target route does not match route_id %q", req.Op, strings.TrimSpace(*routeIDPtr))
		}
	}
	return srv, loc, nil
}

func applyLocationWithdrawnSet(c *config.Config, req patchRequest) (string, error) {
	val := req.Withdrawn
	if val == nil {
		val = req.Enabled
	}
	if val == nil {
		return "", fmt.Errorf("location_set_withdrawn: withdrawn is required")
	}
	srv, loc, err := resolveLocationMutationTarget(c, req)
	if err != nil {
		return "", err
	}
	loc.Withdrawn = *val
	if *val {
		return fmt.Sprintf("route %s%s withdrawn gate enabled", srv.Listen, loc.Match.Path), nil
	}
	return fmt.Sprintf("route %s%s withdrawn gate cleared", srv.Listen, loc.Match.Path), nil
}

// stringSetsEqual reports whether a and b contain the same elements regardless
// of order (multiset equality, so repeated server names are compared exactly).
func stringSetsEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	counts := make(map[string]int, len(a))
	for _, s := range a {
		counts[s]++
	}
	for _, s := range b {
		counts[s]--
		if counts[s] < 0 {
			return false
		}
	}
	return true
}

// normMatchType normalizes a location match type, treating an empty string as
// "prefix" (the default), so two routes that differ only by an implicit vs.
// explicit prefix are compared as equal.
func normMatchType(t string) string {
	if strings.TrimSpace(t) == "" {
		return "prefix"
	}
	return t
}

// locationMatchTaken reports whether a location other than self under the server
// identified by listen + serverNames already has the match (matchType, path),
// so location_set_match never renames a route onto an existing one.
func locationMatchTaken(c *config.Config, listen string, serverNames []string, matchType, path string, self *config.LocationConfig) bool {
	for i := range c.Servers {
		srv := &c.Servers[i]
		if srv.Listen != listen || !stringSetsEqual(srv.ServerNames, serverNames) {
			continue
		}
		for j := range srv.Locations {
			loc := &srv.Locations[j]
			if loc == self {
				continue
			}
			if normMatchType(loc.Match.Type) == matchType && loc.Match.Path == path {
				return true
			}
		}
	}
	return false
}

func patchWebSocketProtocol(value *string) (string, error) {
	if value == nil || strings.TrimSpace(*value) == "" {
		return "", nil
	}
	protocol := strings.TrimSpace(*value)
	switch protocol {
	case "http1", "http3":
		return protocol, nil
	default:
		return "", fmt.Errorf("websocket_upstream_protocol must be %q or %q", "http1", "http3")
	}
}

// setLocationAction replaces a location's action wholesale: it clears every
// action discriminator (and the action-specific helper fields) so no
// conflicting leftover remains, then sets the chosen one. It covers the
// actions the console edits structurally — proxy / gRPC / static / redirect /
// return / deny. Richer actions (transcode, FastCGI/uWSGI, handler plugin) are
// left to raw editing, so the editor offers this op only when the current
// action is already one of the supported ones. The validated re-parse still
// has the final say (e.g. proxy_pass must reference a known upstream). It
// returns the action label for the audit summary.
func setLocationAction(loc *config.LocationConfig, a locationActionPayload) (string, error) {
	kind := strings.ToLower(strings.TrimSpace(a.Kind))
	target := strings.TrimSpace(a.Target)

	// Clear all action discriminators and their action-specific helper fields so
	// the result is a single clean action with no orphaned config.
	loc.Root, loc.Index, loc.TryFiles = "", nil, nil
	loc.DirectoryListing, loc.AllowHidden, loc.CacheControl = false, false, ""
	loc.ProxyPass, loc.GRPC = "", false
	loc.ProxyConnectTimeout, loc.ProxyReadTimeout, loc.ProxySendTimeout = 0, 0, 0
	loc.FastCGIPass, loc.FastCGIParams, loc.UWSGIPass = "", nil, ""
	loc.Redirect, loc.Return, loc.Deny = "", 0, false
	loc.GRPCTranscode, loc.Plugin = nil, ""

	switch kind {
	case "proxy":
		if target == "" {
			return "", fmt.Errorf("location_set_action: the proxy action requires a target")
		}
		loc.ProxyPass = target
	case "grpc_proxy":
		// gRPC reverse proxy: sets proxy_pass and enables the GRPC flag so Jul
		// strips content-type framing and speaks h2c to the backend. The server
		// that owns this location must have h2c enabled (server_toggle_h2c);
		// the caller is responsible for emitting that op.
		if target == "" {
			return "", fmt.Errorf("location_set_action: the grpc_proxy action requires a target")
		}
		loc.ProxyPass = target
		loc.GRPC = true
	case "static":
		if target == "" {
			return "", fmt.Errorf("location_set_action: the static action requires a root path")
		}
		loc.Root = target
		// Caching applies to proxy/fastcgi responses, not a static root; the
		// validated re-parse rejects cache + root, so clear any inherited toggle.
		loc.Cache = false
	case "redirect":
		if target == "" {
			return "", fmt.Errorf("location_set_action: the redirect action requires a target URL")
		}
		loc.Redirect = target
		if a.Status != 0 {
			if a.Status < 300 || a.Status > 399 {
				return "", fmt.Errorf("location_set_action: a redirect status must be in the 3xx range")
			}
			loc.Return = a.Status
		}
	case "return":
		if a.Status == 0 {
			return "", fmt.Errorf("location_set_action: the return action requires a status code")
		}
		loc.Return = a.Status
	case "deny":
		loc.Deny = true
	default:
		return "", fmt.Errorf("location_set_action: unknown action %q (want proxy, grpc_proxy, static, redirect, return, or deny)", a.Kind)
	}
	if kind != "proxy" {
		clearLocationHTTPProxyResilience(loc)
	}
	return kind, nil
}

func clearLocationHTTPProxyResilience(loc *config.LocationConfig) {
	if loc == nil || loc.Resilience == nil {
		return
	}
	loc.Resilience.RetryOn = nil
	if loc.Resilience.MaxConnectionsPerBackend == 0 &&
		loc.Resilience.RetryAttempts == 0 &&
		loc.Resilience.RetryDeadline == 0 &&
		loc.Resilience.RetryBackoffInitial == 0 &&
		loc.Resilience.RetryBackoffMax == 0 {
		loc.Resilience = nil
	}
}

// findUpstream returns a pointer to the upstream pool with the given name.
func findUpstream(c *config.Config, name string) (*config.UpstreamConfig, error) {
	if strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("upstream name is required")
	}
	for i := range c.Upstreams {
		if c.Upstreams[i].Name == name {
			return &c.Upstreams[i], nil
		}
	}
	return nil, fmt.Errorf("no upstream named %q", name)
}

// findUpstreamIndex resolves an upstream pool by name and returns its slice
// index, which upstream_remove needs to delete the pool.
func findUpstreamIndex(c *config.Config, name string) (int, error) {
	if strings.TrimSpace(name) == "" {
		return -1, fmt.Errorf("upstream name is required")
	}
	for i := range c.Upstreams {
		if c.Upstreams[i].Name == name {
			return i, nil
		}
	}
	return -1, fmt.Errorf("no upstream named %q", name)
}

// upstreamReferences returns the "listen path" labels of every route whose
// proxy_pass targets the named upstream (bare name or http(s):// prefixed), so
// upstream_remove can refuse a deletion that would leave a dangling reference
// with an actionable pointer instead of a generic downstream validation error.
func upstreamReferences(c *config.Config, name string) []string {
	targets := map[string]bool{
		name:              true,
		"http://" + name:  true,
		"https://" + name: true,
	}
	var refs []string
	for i := range c.Servers {
		srv := &c.Servers[i]
		for j := range srv.Locations {
			if targets[strings.TrimSpace(srv.Locations[j].ProxyPass)] {
				refs = append(refs, fmt.Sprintf("%s %s", srv.Listen, srv.Locations[j].Match.Path))
			}
		}
	}
	return refs
}

// applyListenerClientAddress writes one trusted-proxy policy to every server
// block sharing req.Listen.
//
// The policy is listener scoped by construction: identity is derived per listen
// address before the Host header selects a block, and configuration validation
// rejects siblings that disagree. Writing every block in one operation is
// therefore the only way to express the change; a per-block edit would either
// be rejected by validation or, worse, describe a policy that is not the one
// applied. A nil payload clears the policy from every block, returning the
// listener to peer-only identity.
func applyListenerClientAddress(c *config.Config, req patchRequest) (string, error) {
	addr := strings.TrimSpace(req.Listen)
	if addr == "" {
		return "", fmt.Errorf("listener_set_client_address: listen is required")
	}
	idx := make([]int, 0, len(c.Servers))
	for i := range c.Servers {
		if strings.TrimSpace(c.Servers[i].Listen) == addr {
			idx = append(idx, i)
		}
	}
	if len(idx) == 0 {
		return "", fmt.Errorf("listener_set_client_address: no server block listens on %s", addr)
	}

	if req.ClientAddress == nil {
		for _, i := range idx {
			c.Servers[i].ClientAddress = nil
		}
		return fmt.Sprintf("listener %s trusted-proxy policy cleared on %s", addr, countUnit(len(idx), "server block")), nil
	}

	policy := config.ClientAddressConfig{
		TrustedProxies: normalizeStringSlice(req.ClientAddress.TrustedProxies),
	}
	if req.ClientAddress.ForwardedHeaders != nil {
		// Preserve the empty-versus-omitted distinction: an explicit [] means
		// no forwarding header is read at all.
		headers := *req.ClientAddress.ForwardedHeaders
		policy.ForwardedHeaders = make([]string, 0, len(headers))
		for _, h := range headers {
			policy.ForwardedHeaders = append(policy.ForwardedHeaders, strings.TrimSpace(h))
		}
	}
	if req.ClientAddress.MaxHops != nil {
		policy.MaxHops = *req.ClientAddress.MaxHops
	}
	for _, i := range idx {
		p := policy
		p.TrustedProxies = append([]string(nil), policy.TrustedProxies...)
		if policy.ForwardedHeaders != nil {
			p.ForwardedHeaders = append([]string{}, policy.ForwardedHeaders...)
		}
		c.Servers[i].ClientAddress = &p
	}
	return fmt.Sprintf("listener %s trusts %s on %s", addr,
		countUnit(len(policy.TrustedProxies), "proxy range"), countUnit(len(idx), "server block")), nil
}
