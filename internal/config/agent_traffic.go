// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"encoding/base64"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"
)

// AgentClassHeader is gateway-owned when agent traffic policies are configured.
const AgentClassHeader = "X-Jul-Client-Class"

func validateAgentURL(value string) bool {
	u, err := url.Parse(value)
	return err == nil && len(value) <= 1024 && u.Scheme == "https" && u.Hostname() != "" &&
		u.Opaque == "" && u.User == nil && u.Fragment == "" && u.RawQuery == "" && !u.ForceQuery
}

func validateAgentTraffic(c *Config, upstreamNames map[string]int) []error {
	var errs []error
	remoteSources := 0
	if len(c.AgentTraffic) > 32 {
		errs = append(errs, fmt.Errorf("agent_traffic: at most 32 policies are supported"))
	}
	for name, policy := range c.AgentTraffic {
		where := "agent_traffic." + name
		add := func(message string) { errs = append(errs, fmt.Errorf("%s: %s", where, message)) }
		if len(name) == 0 || len(name) > 64 || strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") != "" {
			add("policy name must contain 1–64 ASCII letters, digits, hyphens or underscores")
		}
		if policy.Mode != "" && policy.Mode != "observe" && policy.Mode != "enforce" {
			add("mode must be observe or enforce")
		}
		if len(policy.Signers) > 8 || len(policy.Feeds) > 4 || len(policy.Networks) > 4096 || len(policy.Actions) > 4 {
			add("limits per policy are 8 signers, 4 feeds, 4096 networks and 4 actions")
		}
		directories := make(map[string]bool)
		for _, signer := range policy.Signers {
			if signer.Refresh {
				remoteSources++
			}
			if !validateAgentURL(signer.Directory) || directories[signer.Directory] {
				add("each signer needs a unique absolute HTTPS directory URL")
			}
			directories[signer.Directory] = true
			if signer.Refresh && (!c.Egress.Enabled || len(signer.PublicKeys) > 0) {
				add("refresh requires enabled guarded egress and cannot be combined with public_keys")
			}
			if !signer.Refresh && (len(signer.PublicKeys) == 0 || len(signer.PublicKeys) > 16) {
				add("a local signer needs 1–16 public_keys")
			}
			for _, entry := range signer.PublicKeys {
				raw, err := base64.RawURLEncoding.Strict().DecodeString(entry)
				if err != nil || len(raw) != 32 || base64.RawURLEncoding.EncodeToString(raw) != entry {
					add("public_keys entries must be unpadded base64url Ed25519 public keys")
				}
			}
		}
		for _, network := range policy.Networks {
			prefix, err := netip.ParsePrefix(network.CIDR)
			if err != nil || prefix.Addr().Is4In6() || prefix != prefix.Masked() {
				add("network CIDRs must use canonical IPv4 or IPv6 prefixes")
			}
		}
		remoteSources += len(policy.Feeds)
		for _, feed := range policy.Feeds {
			switch feed.Format {
			case "", "cidr_asn":
			case "aws", "google":
				if len(feed.ASNs) != 0 {
					add("ASN filters require the cidr_asn feed format")
				}
			default:
				add("feed format must be cidr_asn, aws or google")
			}
			if !validateAgentURL(feed.URL) || !c.Egress.Enabled || len(feed.ASNs) > 128 {
				add("feeds require absolute HTTPS URLs, enabled guarded egress and at most 128 ASNs")
			}
			for _, asn := range feed.ASNs {
				if asn == 0 {
					add("feed ASNs must be positive")
				}
			}
		}
		classes := make(map[string]bool)
		for _, action := range policy.Actions {
			switch action.Class {
			case "verified_agent", "suspected_agent", "bot", "unknown":
			default:
				add("invalid action class")
			}
			if classes[action.Class] {
				add("at most one action per class is supported")
			}
			classes[action.Class] = true
			if (action.Rate == 0) != (action.Burst == 0) || action.Rate < 0 || action.Rate > 1000000 ||
				action.Burst < 0 || action.Burst > 1000000 || action.Rate == 0 && action.Alternate == "" {
				add("an action needs a positive rate and burst (up to 1000000), an alternate, or both")
			}
			if action.Alternate != "" {
				u, err := url.Parse(action.Alternate)
				if err != nil || u.Hostname() != u.Host || u.User != nil || u.Path != "" || u.RawQuery != "" ||
					u.ForceQuery || u.Fragment != "" || u.Scheme != "http" && u.Scheme != "https" || upstreamNames[u.Host] != 1 {
					add("alternate must be an HTTP(S) reference to a named upstream")
				}
			}
		}
	}
	if remoteSources > 32 {
		errs = append(errs, fmt.Errorf("agent_traffic: at most 32 remote sources are supported"))
	}
	for _, srv := range c.Servers {
		for _, loc := range srv.Locations {
			for _, predicate := range loc.Match.Headers {
				if len(c.AgentTraffic) != 0 && strings.EqualFold(predicate.Name, AgentClassHeader) {
					errs = append(errs, fmt.Errorf("%s is reserved when agent_traffic policies are configured", AgentClassHeader))
				}
			}
			if loc.AgentTraffic == "" {
				for name := range loc.Headers {
					if len(c.AgentTraffic) != 0 && strings.EqualFold(name, AgentClassHeader) {
						errs = append(errs, fmt.Errorf("%s is reserved when agent_traffic policies are configured", AgentClassHeader))
					}
				}
				continue
			}
			policy, ok := c.AgentTraffic[loc.AgentTraffic]
			if !ok {
				errs = append(errs, fmt.Errorf("unknown agent_traffic policy %q", loc.AgentTraffic))
				continue
			}
			where := "route with agent_traffic " + loc.AgentTraffic
			if loc.Root == "" && !LocationUsesHTTPProxy(loc) {
				errs = append(errs, fmt.Errorf("%s: requires static hosting or an HTTP reverse proxy", where))
			}
			if policy.Probe && len(loc.Match.Methods) > 0 && !slices.Contains(loc.Match.Methods, "POST") {
				errs = append(errs, fmt.Errorf("%s: probe signals require a route accepting POST", where))
			}
			if (policy.Probe || policy.Decoy) && (len(loc.Match.Query) > 0 || len(loc.Match.Headers) > 0) {
				errs = append(errs, fmt.Errorf("%s: browser signal routes must match without query or header predicates", where))
			}
			if policy.ForwardClass && !LocationUsesHTTPProxy(loc) {
				errs = append(errs, fmt.Errorf("%s: forward_class requires an HTTP reverse proxy", where))
			}
			for _, action := range policy.Actions {
				if action.Alternate == "" {
					continue
				}
				if !LocationUsesHTTPProxy(loc) || loc.Match.Type != "exact" || len(loc.Rewrites) != 0 {
					errs = append(errs, fmt.Errorf("%s: alternate requires a dedicated exact HTTP proxy route without rewrites", where))
				}
				if loc.Expires != nil || AgentTrafficManagedHeaders(loc.ResponseHeaders) {
					errs = append(errs, fmt.Errorf("%s: alternate requires gateway-owned cache, cookie and sandbox headers", where))
				}
				primary, _ := url.Parse(loc.ProxyPass)
				alternate, _ := url.Parse(action.Alternate)
				if primary != nil && alternate != nil && primary.Host == alternate.Host {
					errs = append(errs, fmt.Errorf("%s: alternate must use a different upstream", where))
				}
			}
		}
	}
	return errs
}

// AgentTrafficManagedHeaders reports response overrides that conflict with
// private browser instrumentation or an isolated alternate response.
func AgentTrafficManagedHeaders(ops []ResponseHeaderOp) bool {
	for _, op := range ops {
		switch strings.ToLower(op.Name) {
		case "cache-control", "expires", "content-security-policy", "content-security-policy-report-only",
			"set-cookie", "location", "refresh", "link", "clear-site-data", "content-encoding", "content-length",
			"x-content-type-options", "content-location", "www-authenticate", "reporting-endpoints", "report-to", "nel":
			return true
		}
	}
	return false
}
