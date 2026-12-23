// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"

	"github.com/pelletier/go-toml/v2"

	"jul/internal/config"
)

// These comparisons do not establish evidence freshness, authorization, trust,
// lifecycle compatibility, or whether the operator's intent is valid.
func proposalRouteIndex(c *config.Config, routeID string) (int, int, bool) {
	if c == nil || routeID == "" {
		return 0, 0, false
	}
	serverIndex, locationIndex, found := 0, 0, false
	for i := range c.Servers {
		for j := range c.Servers[i].Locations {
			loc := &c.Servers[i].Locations[j]
			if loc.RouteID == nil || *loc.RouteID != routeID {
				continue
			}
			if found {
				return 0, 0, false
			}
			serverIndex, locationIndex, found = i, j, true
		}
	}
	return serverIndex, locationIndex, found
}

// proposalRouteSelector accepts only a unique native selector derived from the
// source route ID. It never trusts a client-supplied ordinal.
func proposalRouteSelector(c *config.Config, routeID string) (routeTarget, bool) {
	i, j, ok := proposalRouteIndex(c, routeID)
	if !ok || config.ContainsSecretRef(routeID) {
		return routeTarget{}, false
	}
	srv, loc := &c.Servers[i], &c.Servers[i].Locations[j]
	target := routeTarget{
		Listen: srv.Listen, ServerNames: append([]string{}, srv.ServerNames...),
		MatchType: loc.Match.Type, Path: loc.Match.Path,
	}
	resolvedServer, resolvedLocation, err := findLocationIndex(c, target)
	if err != nil || resolvedServer != i || resolvedLocation != j {
		return routeTarget{}, false
	}
	return target, true
}

func uniqueUpstreamIndex(c *config.Config, name string) (int, bool) {
	if c == nil || name == "" {
		return 0, false
	}
	index, found := 0, false
	for i := range c.Upstreams {
		if c.Upstreams[i].Name != name {
			continue
		}
		if found {
			return 0, false
		}
		index, found = i, true
	}
	return index, found
}

// proposalRouteCopy copies the only slice path that a route comparison edits.
func proposalRouteCopy(c *config.Config, serverIndex int) config.Config {
	out := *c
	out.Servers = slices.Clone(c.Servers)
	out.Servers[serverIndex].Locations = slices.Clone(c.Servers[serverIndex].Locations)
	return out
}

func proposalConfigEqual(a, b *config.Config) bool {
	if a == nil || b == nil {
		return false
	}
	left, err := config.Marshal(a)
	if err != nil {
		return false
	}
	right, err := config.Marshal(b)
	return err == nil && bytes.Equal(left, right) && proposalConfigShapeEqual(reflect.ValueOf(a), reflect.ValueOf(b), "")
}

// Canonical TOML can omit a present empty value. Compare presence separately so
// an inherited pointer cannot be mistaken for an explicit empty override.
func proposalConfigShapeEqual(a, b reflect.Value, field string) bool {
	if !a.IsValid() || !b.IsValid() || a.Type() != b.Type() {
		return !a.IsValid() && !b.IsValid()
	}
	switch a.Kind() {
	case reflect.Interface, reflect.Pointer:
		if a.IsNil() || b.IsNil() {
			return a.IsNil() && b.IsNil()
		}
		return proposalConfigShapeEqual(a.Elem(), b.Elem(), field)
	case reflect.Struct:
		for i := 0; i < a.NumField(); i++ {
			f := a.Type().Field(i)
			if f.PkgPath == "" && !proposalConfigShapeEqual(a.Field(i), b.Field(i), a.Type().Name()+"."+f.Name) {
				return false
			}
		}
	case reflect.Slice:
		if a.Len() != b.Len() || (a.IsNil() != b.IsNil() && !proposalNormalizedEmptySlice(field)) {
			return false
		}
		for i := 0; i < a.Len(); i++ {
			if !proposalConfigShapeEqual(a.Index(i), b.Index(i), "") {
				return false
			}
		}
	case reflect.Map:
		if a.Len() != b.Len() || (a.IsNil() != b.IsNil() && field != "MIMEConfig.Types") {
			return false
		}
		iter := a.MapRange()
		for iter.Next() {
			if !proposalConfigShapeEqual(iter.Value(), b.MapIndex(iter.Key()), "") {
				return false
			}
		}
	case reflect.Array:
		for i := 0; i < a.Len(); i++ {
			if !proposalConfigShapeEqual(a.Index(i), b.Index(i), "") {
				return false
			}
		}
	}
	return true
}

func proposalNormalizedEmptySlice(field string) bool {
	switch field {
	case "ServerConfig.ServerNames", "ServerConfig.Plugins",
		"LocationConfig.Index", "LocationConfig.TryFiles", "LocationConfig.Rewrites", "LocationConfig.Plugins",
		"AdminRBACConfig.Roles", "AdminRBACConfig.Principals",
		"AdminOIDCConfig.Scopes", "AdminOIDCConfig.Subjects", "AdminOIDCConfig.Groups",
		"BackendTLSConfig.PeerIdentities",
		"PluginConfig.AllowedHosts",
		"CompressionConfig.Encoders", "CompressionConfig.Types",
		"EgressConfig.Allow", "WAFConfig.DirectivesFiles":
		return true
	default:
		return false
	}
}

// Compare the authoritative source directly with the candidate: the native
// preview's reparsed baseline may already have normalized omitted fields.
func proposalOnlyRouteTarget(before, after *config.Config, routeID, target string) bool {
	i, j, ok := proposalRouteIndex(before, routeID)
	if !ok || target == "" || before.Servers[i].Locations[j].ProxyPass == target {
		return false
	}
	if _, _, ok := proposalRouteIndex(after, routeID); !ok {
		return false
	}
	expected := proposalRouteCopy(before, i)
	expected.Servers[i].Locations[j].ProxyPass = target
	return proposalConfigEqual(&expected, after)
}

func proposalOnlyHealthPath(before, after *config.Config, pool, path string) bool {
	i, ok := uniqueUpstreamIndex(before, pool)
	if !ok || path == "" {
		return false
	}
	if _, ok := uniqueUpstreamIndex(after, pool); !ok {
		return false
	}
	check := before.Upstreams[i].HealthCheck
	if check == nil || !check.Enabled || (check.Type != "" && check.Type != "http") || check.Path == path {
		return false
	}
	expected := *before
	expected.Upstreams = slices.Clone(before.Upstreams)
	health := *check
	health.Path = path
	expected.Upstreams[i].HealthCheck = &health
	return proposalConfigEqual(&expected, after)
}

func proposalOnlyRouteRate(before, after *config.Config, routeID string, rate int) bool {
	i, j, ok := proposalRouteIndex(before, routeID)
	if !ok {
		return false
	}
	if _, _, ok := proposalRouteIndex(after, routeID); !ok {
		return false
	}
	limit := before.Servers[i].Locations[j].RateLimit
	if limit == nil || !limit.Enabled || limit.Burst <= 0 || limit.Key == "" || rate <= 0 || rate >= limit.Rate {
		return false
	}
	expected := proposalRouteCopy(before, i)
	policy := *limit
	policy.Rate = rate
	expected.Servers[i].Locations[j].RateLimit = &policy
	return proposalConfigEqual(&expected, after)
}

func proposalOnlyBackendTLSName(before, after *config.Config, routeID, name string) bool {
	i, j, ok := proposalRouteIndex(before, routeID)
	if !ok {
		return false
	}
	policy := before.Servers[i].Locations[j].BackendTLS
	if policy == nil || policy.InsecureSkipVerify || policy.ServerName == name {
		return false
	}
	expected := proposalRouteCopy(before, i)
	updated := *policy
	updated.ServerName = name
	expected.Servers[i].Locations[j].BackendTLS = &updated
	return proposalConfigEqual(&expected, after)
}

// raw must be the authoritative source bytes, not a marshaled Config: parsing
// fills rate-limit defaults and cannot prove that fields were authored.
func proposalExplicitRouteRate(raw []byte, routeID string) (bool, error) {
	cfg, err := config.Parse(raw)
	if err != nil {
		return false, err
	}
	i, j, ok := proposalRouteIndex(cfg, routeID)
	if !ok {
		return false, nil
	}
	var source struct {
		Servers []struct {
			Locations []struct {
				RateLimit *struct {
					Enabled *bool   `toml:"enabled"`
					Burst   *int    `toml:"burst"`
					Key     *string `toml:"key"`
				} `toml:"rate_limit"`
			} `toml:"locations"`
		} `toml:"servers"`
	}
	if err := toml.Unmarshal(raw, &source); err != nil {
		return false, fmt.Errorf("decode route rate field presence: %w", err)
	}
	if i >= len(source.Servers) || j >= len(source.Servers[i].Locations) {
		return false, fmt.Errorf("source route coordinates do not match parsed configuration")
	}
	presence := source.Servers[i].Locations[j].RateLimit
	limit := cfg.Servers[i].Locations[j].RateLimit
	return presence != nil && presence.Enabled != nil && *presence.Enabled &&
		presence.Burst != nil && *presence.Burst > 0 && presence.Key != nil && *presence.Key != "" &&
		limit != nil && limit.Enabled && *presence.Burst == limit.Burst && *presence.Key == limit.Key, nil
}
