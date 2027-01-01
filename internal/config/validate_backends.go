// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"

	"jul/internal/backendtls"
	"jul/internal/clientaddr"
)

// grpcHealthServiceMaxLen bounds the grpc.health.v1.HealthCheckRequest service
// name. gRPC full service names are short dotted package.Service identifiers in
// practice; this is a generous safety bound, not a protocol requirement.
const grpcHealthServiceMaxLen = 256

// This file holds the backend-facing validators — L4 stream listeners, active
// health checks, and dynamic service discovery — split out of validate.go to
// keep each validation file focused and under the size bar (Finding CQ-3).

// validateStreams checks the [[stream]] L4 proxy listeners. It validates
// structure only (addresses, protocol, target references, mode keywords);
// whether L4 proxying is compiled in is reported at startup by
// internal/stream.Check, which fails a lean build that declares any stream.
func validateStreams(streams []StreamServer, upstreamNames map[string]int) []error {
	var errs []error
	seen := map[string]int{}
	for i, st := range streams {
		where := fmt.Sprintf("stream[%d]", i)
		if strings.TrimSpace(st.Listen) == "" {
			errs = append(errs, fmt.Errorf("%s: 'listen' is required", where))
		}
		proto := strings.ToLower(strings.TrimSpace(st.Protocol))
		switch proto {
		case "", "tcp", "udp":
		default:
			errs = append(errs, fmt.Errorf("%s: invalid protocol %q (want tcp or udp)", where, st.Protocol))
		}
		if proto == "" {
			proto = "tcp"
		}
		// One listener may not be claimed by two stream blocks of the same proto.
		if st.Listen != "" {
			key := proto + "/" + st.Listen
			seen[key]++
			if seen[key] == 2 {
				errs = append(errs, fmt.Errorf("%s: duplicate %s listener %q", where, proto, st.Listen))
			}
		}
		// A stream must have at least one target: a default proxy_pass and/or
		// SNI routes.
		if strings.TrimSpace(st.ProxyPass) == "" && len(st.SNIRoutes) == 0 && len(st.ALPNRoutes) == 0 {
			errs = append(errs, fmt.Errorf("%s: 'proxy_pass', 'sni_routes' or 'alpn_routes' is required", where))
		}
		if strings.TrimSpace(st.ProxyPass) != "" {
			errs = append(errs, validateStreamTarget(st.ProxyPass, upstreamNames, where+".proxy_pass")...)
		}
		for host, target := range st.SNIRoutes {
			if strings.TrimSpace(host) == "" {
				errs = append(errs, fmt.Errorf("%s.sni_routes: empty SNI host key", where))
			}
			errs = append(errs, validateStreamTarget(target, upstreamNames, fmt.Sprintf("%s.sni_routes[%q]", where, host))...)
		}
		if err := ValidateStreamALPNRoutes(st.ALPNRoutes); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", where, err))
		}
		for j, rule := range st.ALPNRoutes {
			errs = append(errs, validateStreamTarget(rule.ProxyPass, upstreamNames, fmt.Sprintf("%s.alpn_routes[%d].proxy_pass", where, j))...)
		}
		// SNI routing, TLS passthrough, and the PROXY protocol are TCP-only in v1.
		if proto == "udp" {
			if len(st.ALPNRoutes) > 0 {
				errs = append(errs, fmt.Errorf("%s: 'alpn_routes' is only supported for tcp streams", where))
			}
			if len(st.SNIRoutes) > 0 {
				errs = append(errs, fmt.Errorf("%s: 'sni_routes' is only supported for tcp streams", where))
			}
			if st.TLSPassthrough {
				errs = append(errs, fmt.Errorf("%s: 'tls_passthrough' is only supported for tcp streams", where))
			}
			if strings.TrimSpace(st.ProxyProtocol) != "" {
				errs = append(errs, fmt.Errorf("%s: 'proxy_protocol' is only supported for tcp streams", where))
			}
		}
		switch strings.ToLower(strings.TrimSpace(st.ProxyProtocol)) {
		case "", "in", "out", "both":
		default:
			errs = append(errs, fmt.Errorf("%s: invalid proxy_protocol %q (want in, out, or both)", where, st.ProxyProtocol))
		}
		errs = append(errs, validateStreamTrustedProxies(st, where)...)
		if st.ConnectTimeout < 0 {
			errs = append(errs, fmt.Errorf("%s: 'connect_timeout' must not be negative", where))
		}
		if st.IdleTimeout < 0 {
			errs = append(errs, fmt.Errorf("%s: 'idle_timeout' must not be negative", where))
		}
		if st.MaxUDPSessions < 0 {
			errs = append(errs, fmt.Errorf("%s: 'max_udp_sessions' must not be negative", where))
		}
	}
	return errs
}

// IsGroupAddress reports whether ip is a multicast or limited-broadcast
// destination: 224.0.0.0/4, 255.255.255.255 or ff00::/8.
func IsGroupAddress(ip net.IP) bool {
	return ip.IsMulticast() || ip.Equal(net.IPv4bcast)
}

// validateUDPStreamBackends rejects multicast and broadcast destinations on UDP
// streams (#511). The relay keeps one connected socket per client, so only
// replies from the dialed address are delivered. Group members answer from
// their own unicast addresses, so every reply would be dropped silently.
// Hostnames resolve at dial time; the relay refuses a group address there.
func validateUDPStreamBackends(c *Config) []error {
	upstreams := make(map[string]UpstreamConfig, len(c.Upstreams))
	for _, up := range c.Upstreams {
		upstreams[up.Name] = up
	}
	var errs []error
	for i, st := range c.Streams {
		if !strings.EqualFold(strings.TrimSpace(st.Protocol), "udp") {
			continue
		}
		target := strings.TrimSpace(st.ProxyPass)
		addrs := []string{target}
		if up, ok := upstreams[target]; ok {
			addrs = addrs[:0]
			for _, s := range up.Servers {
				addrs = append(addrs, s.Address)
			}
		}
		for _, addr := range addrs {
			host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
			if err != nil {
				continue // reported by validateStreamTarget / upstream validation
			}
			if zone := strings.IndexByte(host, '%'); zone >= 0 {
				host = host[:zone]
			}
			if ip := net.ParseIP(host); ip != nil && IsGroupAddress(ip) {
				errs = append(errs, fmt.Errorf("stream[%d]: UDP backend %q is a multicast or broadcast address; the relay only accepts replies from the address it dialed, so group members' unicast replies would never be delivered (see docs/stream.md)", i, addr))
			}
		}
	}
	return errs
}

func validateDiscoveryConsumers(c *Config) []error {
	httpOnly := make(map[string]bool)
	for _, up := range c.Upstreams {
		if d := up.Discovery; d != nil && d.Kubernetes != nil && d.Kubernetes.AuthoritativeEmpty {
			httpOnly[up.Name] = true
		}
	}
	if len(httpOnly) == 0 {
		return nil
	}
	var errs []error
	for i, st := range c.Streams {
		for _, target := range streamTargets(st) {
			if httpOnly[target] {
				errs = append(errs, fmt.Errorf("stream[%d]: upstream %q enables kubernetes.authoritative_empty, which is only supported for HTTP pools", i, target))
			}
		}
	}
	for i, srv := range c.Servers {
		for j, loc := range srv.Locations {
			if httpOnly[loc.FastCGIPass] || httpOnly[loc.UWSGIPass] ||
				loc.GRPCTranscode != nil && httpOnly[loc.GRPCTranscode.Target] {
				errs = append(errs, fmt.Errorf("servers[%d].locations[%d]: kubernetes.authoritative_empty is not supported on an upstream used by FastCGI, uWSGI or gRPC transcoding", i, j))
			}
		}
	}
	return errs
}

// validateMemberIntentConsumers rejects member intent on unqualified protocols.
func validateMemberIntentConsumers(c *Config) []error {
	httpOnly := make(map[string]bool)
	for _, up := range c.Upstreams {
		for _, member := range up.Servers {
			if member.Maintenance || member.Backup {
				httpOnly[up.Name] = true
				break
			}
		}
	}
	if len(httpOnly) == 0 {
		return nil
	}
	var errs []error
	for i, st := range c.Streams {
		for _, target := range streamTargets(st) {
			if httpOnly[target] {
				errs = append(errs, fmt.Errorf("stream[%d]: upstream %q enables member maintenance or backup, which is only supported for HTTP reverse-proxy pools", i, target))
			}
		}
	}
	for i, srv := range c.Servers {
		for j, loc := range srv.Locations {
			if httpOnly[loc.FastCGIPass] || httpOnly[loc.UWSGIPass] || loc.GRPCTranscode != nil && httpOnly[loc.GRPCTranscode.Target] {
				errs = append(errs, fmt.Errorf("servers[%d].locations[%d]: member maintenance or backup is not supported on an upstream used by FastCGI, uWSGI or gRPC transcoding", i, j))
			}
		}
	}
	return errs
}

// validateStreamTrustedProxies checks the trusted-proxy set that governs an
// inbound PROXY header.
//
// A PROXY header is an assertion, not a kernel fact: whoever may send one
// chooses the address the listener reports and re-emits to the backend. Since
// L4 backends commonly authorise by source address, believing it from any peer
// would hand that decision to the client. The set is therefore required
// whenever a header is ingested, and rejected when none is, so the
// configuration cannot imply a boundary that is never enforced.
func validateStreamTrustedProxies(st StreamServer, where string) []error {
	var errs []error
	ingests := false
	switch strings.ToLower(strings.TrimSpace(st.ProxyProtocol)) {
	case "in", "both":
		ingests = true
	}
	for i, raw := range st.TrustedProxies {
		if _, err := clientaddr.ParsePrefix(raw); err != nil {
			errs = append(errs, fmt.Errorf("%s.trusted_proxies[%d]: %v", where, i, err))
		}
	}
	switch {
	case ingests && len(st.TrustedProxies) == 0:
		errs = append(errs, fmt.Errorf("%s: 'trusted_proxies' is required when proxy_protocol ingests a header (%q or %q); list the proxies permitted to assert a client address", where, "in", "both"))
	case !ingests && len(st.TrustedProxies) > 0:
		errs = append(errs, fmt.Errorf("%s: 'trusted_proxies' applies only when proxy_protocol is %q or %q; remove it or set proxy_protocol", where, "in", "both"))
	}
	return errs
}

// validateStreamTarget checks that a stream target is either a known upstream
// name or a literal host:port address.
func validateStreamTarget(target string, upstreamNames map[string]int, where string) []error {
	target = strings.TrimSpace(target)
	if target == "" {
		return []error{fmt.Errorf("%s: target is empty", where)}
	}
	if _, ok := upstreamNames[target]; ok {
		return nil
	}
	if _, _, err := net.SplitHostPort(target); err != nil {
		return []error{fmt.Errorf("%s: target %q is neither a known upstream nor a host:port address", where, target)}
	}
	return nil
}

// validateHealthCheck checks an upstream's active health-check block. It assumes
// defaults have been applied, so it validates the effective values: the probe
// type, that HTTP probes carry a path, positive interval/timeout with timeout
// strictly below the interval (so a probe finishes before the next round), and
// thresholds of at least one. It is a no-op when nil or disabled.
func validateHealthCheck(h *HealthCheckConfig, where string) []error {
	if h == nil || !h.Enabled {
		return nil
	}
	var errs []error
	errs = append(errs, validateHealthRequest(h, where)...)
	switch h.Type {
	case "http":
		if strings.TrimSpace(h.Path) == "" {
			errs = append(errs, fmt.Errorf("%s: 'path' is required for http health checks", where))
		}
		for _, code := range h.ExpectStatus {
			if code < 100 || code > 599 {
				errs = append(errs, fmt.Errorf("%s: invalid expect_status %d (want 100-599)", where, code))
			}
		}
	case "tcp":
		// No path/status semantics for raw TCP connect probes.
	case "grpc":
		// Whether the build can actually serve it (the "grpc" tag) is reported
		// clearly at pool-build time by internal/upstream, the same convention
		// used for grpc = true native passthrough (see validate_location.go).
		errs = append(errs, validateGRPCHealthFields(h, where)...)
	default:
		errs = append(errs, fmt.Errorf("%s: invalid type %q (want http, tcp, or grpc)", where, h.Type))
	}
	if h.Type != "grpc" && h.Service != "" {
		errs = append(errs, fmt.Errorf("%s: 'service' only applies to type = \"grpc\"; remove it or set type = \"grpc\"", where))
	}
	if h.Interval <= 0 {
		errs = append(errs, fmt.Errorf("%s: interval must be greater than 0", where))
	}
	if h.Timeout <= 0 {
		errs = append(errs, fmt.Errorf("%s: timeout must be greater than 0", where))
	}
	if h.Interval > 0 && h.Timeout > 0 && h.Timeout >= h.Interval {
		errs = append(errs, fmt.Errorf("%s: timeout (%s) must be less than interval (%s)", where, h.Timeout.Std(), h.Interval.Std()))
	}
	if h.HealthyThreshold < 1 {
		errs = append(errs, fmt.Errorf("%s: healthy_threshold must be at least 1", where))
	}
	if h.UnhealthyThreshold < 1 {
		errs = append(errs, fmt.Errorf("%s: unhealthy_threshold must be at least 1", where))
	}
	return errs
}

// validateGRPCHealthFields checks the fields specific to type = "grpc". Service
// is optional: empty means whole-server health per the standard protocol, and a
// non-empty value is bounded and free of control characters. The http-only
// fields (path/expect_status/expect_body) are rejected outright rather than
// silently ignored: a field that looks meaningful but has no effect is worse
// than an error (#427 amendment).
func validateGRPCHealthFields(h *HealthCheckConfig, where string) []error {
	var errs []error
	svc := strings.TrimSpace(h.Service)
	if len(svc) > grpcHealthServiceMaxLen {
		errs = append(errs, fmt.Errorf("%s: 'service' is %d bytes, want at most %d", where, len(svc), grpcHealthServiceMaxLen))
	}
	for _, r := range svc {
		if r < 0x20 || r == 0x7f {
			errs = append(errs, fmt.Errorf("%s: 'service' contains control characters", where))
			break
		}
	}
	if strings.TrimSpace(h.Path) != "" {
		errs = append(errs, fmt.Errorf("%s: 'path' does not apply to type = \"grpc\"; remove it", where))
	}
	if len(h.ExpectStatus) > 0 {
		errs = append(errs, fmt.Errorf("%s: 'expect_status' does not apply to type = \"grpc\"; remove it", where))
	}
	if h.ExpectBody != "" {
		errs = append(errs, fmt.Errorf("%s: 'expect_body' does not apply to type = \"grpc\"; remove it", where))
	}
	return errs
}

// discoveryEnabled reports whether a discovery block selects a non-static
// provider (so the upstream's backend set is resolved dynamically rather than
// read from the static Servers list).
func discoveryEnabled(d *DiscoveryConfig) bool {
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

// validateDiscovery checks an upstream's dynamic discovery block. It validates
// the provider type and the per-provider required fields. It is a no-op when nil
// or static. The "consul"/"kubernetes" types are accepted here regardless of
// build tags: a build lacking the provider rejects the config at startup/reload
// (the discoverer factory errors), the same model as other gated features.
func validateDiscovery(d *DiscoveryConfig, where string) []error {
	if d == nil {
		return nil
	}
	var errs []error
	typ := strings.ToLower(strings.TrimSpace(d.Type))
	if d.Kubernetes != nil && d.Kubernetes.AuthoritativeEmpty && typ != "kubernetes" {
		errs = append(errs, fmt.Errorf("%s: kubernetes.authoritative_empty requires type = %q", where, "kubernetes"))
	}
	switch typ {
	case "", "static":
		return errs
	case "dns":
		if strings.TrimSpace(d.Target) == "" {
			errs = append(errs, fmt.Errorf("%s: 'target' is required for dns discovery (want host:port)", where))
		} else if _, port, err := net.SplitHostPort(d.Target); err != nil || strings.TrimSpace(port) == "" {
			errs = append(errs, fmt.Errorf("%s: dns target %q must be host:port (A/AAAA records carry no port)", where, d.Target))
		}
	case "dns_srv":
		if strings.TrimSpace(d.Target) == "" {
			errs = append(errs, fmt.Errorf("%s: 'target' is required for dns_srv discovery (the SRV name)", where))
		}
	case "consul":
		if d.Consul == nil || strings.TrimSpace(d.Consul.Service) == "" {
			errs = append(errs, fmt.Errorf("%s: consul discovery requires [consul] with a 'service'", where))
		}
		if d.Consul != nil && strings.TrimSpace(d.Consul.Address) != "" {
			if u, err := url.Parse(d.Consul.Address); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				errs = append(errs, fmt.Errorf("%s: consul address %q must be an http(s) URL", where, d.Consul.Address))
			}
		}
		if d.Consul != nil && d.Consul.TLS != nil {
			for _, err := range backendtls.Validate(d.Consul.TLS.Options()) {
				errs = append(errs, fmt.Errorf("%s.consul.tls: %w", where, err))
			}
		}
	case "kubernetes":
		if d.Kubernetes == nil || strings.TrimSpace(d.Kubernetes.Service) == "" || strings.TrimSpace(d.Kubernetes.Namespace) == "" {
			errs = append(errs, fmt.Errorf("%s: kubernetes discovery requires [kubernetes] with 'namespace' and 'service'", where))
		}
		if d.Kubernetes != nil && strings.TrimSpace(d.Kubernetes.APIServer) != "" {
			if u, err := url.Parse(d.Kubernetes.APIServer); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				errs = append(errs, fmt.Errorf("%s: kubernetes api_server %q must be an http(s) URL", where, d.Kubernetes.APIServer))
			}
		}
	default:
		errs = append(errs, fmt.Errorf("%s: invalid type %q (want static|dns|dns_srv|consul|kubernetes)", where, d.Type))
	}
	if d.Refresh < 0 {
		errs = append(errs, fmt.Errorf("%s: refresh must not be negative", where))
	}
	return errs
}

// validateBackendTLS checks one backend_tls block. Structure and cross-field
// rules come from internal/backendtls, so configuration validation and the
// runtime resolver can never disagree about what is acceptable; this function
// adds the file-readability checks and the canonical path prefix.
//
// insecure_skip_verify is accepted here by design (ADR 0016 §8): a field whose
// only purpose is opting into an insecure mode cannot be a validation
// rejection, or it is unusable and the emergency path disappears. `jul lint`
// reports it as an error instead. Self-contradictory combinations are still
// hard errors, and those come from backendtls.Validate.
func validateBackendTLS(c *BackendTLSConfig, where string, checkFiles bool) []error {
	if c == nil {
		return nil
	}
	var errs []error
	for _, err := range backendtls.Validate(c.Options()) {
		errs = append(errs, fmt.Errorf("%s.%v", where, err))
	}
	if !checkFiles {
		return errs
	}
	for _, f := range []struct {
		field, path string
	}{
		{"ca_file", c.CAFile},
		{"client_cert", c.ClientCert},
		{"client_key", c.ClientKey},
	} {
		path := strings.TrimSpace(f.path)
		if path == "" || strings.HasPrefix(path, "-----BEGIN") {
			continue
		}
		if info, err := os.Stat(path); err != nil {
			errs = append(errs, fmt.Errorf("%s.%s: %q is not readable: %v", where, f.field, path, err))
		} else if info.IsDir() {
			errs = append(errs, fmt.Errorf("%s.%s: %q is a directory, want a PEM file", where, f.field, path))
		}
	}
	return errs
}

// LocationProxyBackendTLS reports the transport of HTTP, gRPC, and CGI backends.
// The second result is false for other actions or an unrecognized scheme.
func LocationProxyBackendTLS(loc LocationConfig) (usesTLS, known bool) {
	if loc.GRPCTranscode != nil {
		return loc.GRPCTranscode.TLS, true
	}
	if loc.ProxyPass == "" {
		return false, loc.FastCGIPass != "" || loc.UWSGIPass != ""
	}
	u, err := url.Parse(loc.ProxyPass)
	if err != nil {
		return false, false
	}
	switch u.Scheme {
	case "https":
		return true, true
	case "http":
		return false, true
	default:
		return false, false
	}
}

// locationUsesTLSBackend rejects a backend_tls block that cannot apply.
func locationUsesTLSBackend(loc LocationConfig) bool {
	usesTLS, _ := LocationProxyBackendTLS(loc)
	return usesTLS
}

// validateUnixBackends rejects the combinations a unix-socket backend cannot
// satisfy.
//
// An HTTP probe needs a URL, and a unix socket has no host to put in one, so an
// http health check over a unix-socket backend could never run. Accepting it
// would leave the operator with a pool whose probes silently never succeed.
func validateUnixBackends(up UpstreamConfig, where string) []error {
	var errs []error
	for i, s := range up.Servers {
		if !strings.HasPrefix(s.Address, "unix:") {
			continue
		}
		path := strings.TrimPrefix(s.Address, "unix:")
		if strings.TrimSpace(path) == "" {
			errs = append(errs, fmt.Errorf("%s.servers[%d]: unix socket path is empty (want unix:/path/to/socket.sock)", where, i))
		}
		if up.BackendTLS != nil {
			errs = append(errs, fmt.Errorf("%s.backend_tls: cannot be used with unix socket backend %q; HTTP over unix sockets is plaintext only", where, s.Address))
		}
		if up.HealthCheck != nil && up.HealthCheck.Enabled && up.HealthCheck.Type == "http" {
			errs = append(errs, fmt.Errorf("%s.servers[%d]: health_check.type = \"http\" cannot probe the unix socket %q; use type = \"tcp\"", where, i, s.Address))
		}
		if up.HealthCheck != nil && up.HealthCheck.Enabled && up.HealthCheck.Type == "grpc" {
			errs = append(errs, fmt.Errorf("%s.servers[%d]: health_check.type = \"grpc\" cannot probe the unix socket %q; gRPC health checks require a TCP backend", where, i, s.Address))
		}
	}
	return errs
}
