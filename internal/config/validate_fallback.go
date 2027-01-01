// Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
)

func validateFallbackUpstreams(c *Config) []error {
	if !slices.ContainsFunc(c.Upstreams, func(u UpstreamConfig) bool { return u.FallbackUpstream != "" }) {
		return nil
	}
	byName := make(map[string]UpstreamConfig, len(c.Upstreams))
	for _, up := range c.Upstreams {
		byName[up.Name] = up
	}
	owners := make(map[string]string)
	schemes := make(map[string]string)
	var errs []error
	for i, up := range c.Upstreams {
		name := up.FallbackUpstream
		if name == "" {
			continue
		}
		where := fmt.Sprintf("upstreams[%d].fallback_upstream", i)
		provider := ""
		if up.Discovery != nil {
			provider = strings.ToLower(strings.TrimSpace(up.Discovery.Type))
		}
		if provider != "dns" && provider != "kubernetes" {
			errs = append(errs, fmt.Errorf("%s: primary %q requires dns or kubernetes discovery", where, up.Name))
		}
		u, err := url.Parse("http://" + name)
		other, found := byName[name]
		switch {
		case err != nil || u.Host != name || u.User != nil || !found:
			errs = append(errs, fmt.Errorf("%s: %q is not a named fallback upstream", where, name))
			continue
		case name == up.Name:
			errs = append(errs, fmt.Errorf("%s: primary %q cannot reference itself", where, name))
		case other.FallbackUpstream != "":
			errs = append(errs, fmt.Errorf("%s: fallback %q must not declare another fallback (chains and cycles are unsupported)", where, name))
		case discoveryEnabled(other.Discovery):
			errs = append(errs, fmt.Errorf("%s: fallback %q must have static membership", where, name))
		}
		if owner, exists := owners[name]; exists && owner != up.Name {
			errs = append(errs, fmt.Errorf("%s: fallback %q is already owned by primary %q", where, name, owner))
		} else {
			owners[name] = up.Name
		}
		if other.BackendTLS != nil && other.BackendTLS.InsecureSkipVerify {
			errs = append(errs, fmt.Errorf("%s: fallback %q cannot disable backend TLS verification", where, name))
		}
		for _, p := range []UpstreamConfig{up, other} {
			if strings.EqualFold(strings.TrimSpace(p.WebSocketUpstreamProtocol), "http3") ||
				slices.ContainsFunc(p.Servers, func(s UpstreamServer) bool { return strings.HasPrefix(s.Address, "unix:") }) {
				errs = append(errs, fmt.Errorf("%s: upstream %q uses an unsupported fallback transport (WebSocket over HTTP/3 or Unix socket)", where, p.Name))
			}
		}
	}

	reject := func(target, where string) {
		if _, owned := owners[target]; owned || byName[target].FallbackUpstream != "" {
			errs = append(errs, fmt.Errorf("%s: upstream %q in a fallback pair can only be used via the pair's HTTP reverse-proxy route", where, target))
		}
	}
	for i, st := range c.Streams {
		for _, target := range streamTargets(st) {
			reject(target, fmt.Sprintf("stream[%d]", i))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.AgentTraffic)) {
		for i, action := range c.AgentTraffic[name].Actions {
			if ref, ok := upstreamRefOf(action.Alternate); ok {
				reject(ref, fmt.Sprintf("agent_traffic.%s.actions[%d].alternate", name, i))
			}
		}
	}
	for i, srv := range c.Servers {
		for j, loc := range srv.Locations {
			where := fmt.Sprintf("servers[%d].locations[%d]", i, j)
			reject(strings.TrimSpace(loc.FastCGIPass), where+".fastcgi_pass")
			reject(strings.TrimSpace(loc.UWSGIPass), where+".uwsgi_pass")
			if loc.GRPCTranscode != nil {
				reject(loc.GRPCTranscode.Target, where+".grpc_transcode.target")
			}
			if loc.Auth != nil {
				if loc.Auth.ForwardAuth != nil {
					reject(ResolveAuthUpstreamName(c, loc.Auth.ForwardAuth.URL), where+".auth.forward_auth.url")
				}
				if loc.Auth.JWT != nil {
					reject(ResolveAuthUpstreamName(c, loc.Auth.JWT.JWKSURL), where+".auth.jwt.jwks_url")
				}
			}
			u, err := url.Parse(loc.ProxyPass)
			if err != nil || u.Host == "" {
				continue
			}
			if _, owned := owners[u.Host]; owned || !LocationUsesHTTPProxy(loc) {
				reject(u.Host, where+".proxy_pass")
				continue
			}
			up := byName[u.Host]
			if up.FallbackUpstream == "" {
				continue
			}
			if old, set := schemes[up.Name]; set && old != u.Scheme {
				errs = append(errs, fmt.Errorf("%s.proxy_pass: fallback pair for %q must use one serving scheme (http or https)", where, up.Name))
			}
			schemes[up.Name] = u.Scheme
			if loc.Cache || loc.BackendTLS != nil {
				errs = append(errs, fmt.Errorf("%s: fallback routes cannot enable cache or override pool backend_tls", where))
			}
			if u.Scheme == "http" && (up.BackendTLS != nil || byName[up.FallbackUpstream].BackendTLS != nil) {
				errs = append(errs, fmt.Errorf("%s.proxy_pass: fallback pair has backend_tls; use https", where))
			}
		}
	}
	return errs
}
