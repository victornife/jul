// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"fmt"
	"net/http"
	"sort"
	"strings"

	"jul/internal/config"
)

// This file holds the read-only status/projection handlers (upstreams, certs,
// and the runtime feature-status overview), split out of api.go to keep each
// admin API file focused and under the size bar (Finding CQ-3).

// handleUpstreams serves the live upstream pools and backend health as JSON. It
// returns an empty array (not null) when no hook is wired so the console renders
// a clean empty state.
func (s *Server) handleUpstreams(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	out := []UpstreamStatus{}
	if s.deps.Upstreams != nil {
		if got := s.deps.Upstreams(); got != nil {
			out = got
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// handleCerts serves the configured-certificate panel data as JSON.
func (s *Server) handleCerts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	out := []CertStatus{}
	if s.deps.Certs != nil {
		if got := s.deps.Certs(); got != nil {
			out = got
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// FeatureStatus is one row of the console runtime-status overview: a shipped
// capability, the group it belongs to, whether it is active in the running
// configuration, and a short human-readable detail. It never carries secrets
// (tokens, file paths, or backend addresses) — only counts and flags.
type FeatureStatus struct {
	Group  string `json:"group"`
	Name   string `json:"name"`
	Active bool   `json:"active"`
	Detail string `json:"detail,omitempty"`
}

// servingStatusConfig prefers the published, unresolved configuration so staged
// restart changes do not appear active or disclose resolved secret values.
func (s *Server) servingStatusConfig(fallback *config.Config) *config.Config {
	raw, _ := s.servingStatusConfigs(fallback)
	return raw
}

func (s *Server) servingStatusConfigs(fallback *config.Config) (*config.Config, *config.Config) {
	if s.deps.LiveSnapshot != nil {
		if live := s.deps.LiveSnapshot(); live.RawConfig != nil {
			effective := live.EffectiveConfig
			if effective == nil || len(effective.Servers) != len(live.RawConfig.Servers) {
				effective = live.RawConfig
			}
			return live.RawConfig, effective
		}
	}
	return fallback, fallback
}

// handleStatus serves a grouped overview of shipped capabilities.
func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	out := []FeatureStatus{}
	if s.deps.LoadConfig != nil {
		if cfg, err := s.deps.LoadConfig(); err == nil && cfg != nil {
			out = s.runtimeStatus(s.servingStatusConfig(cfg))
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// countUnit renders "<n> <unit>" with a naive plural so details read naturally.
func countUnit(n int, unit string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, unit)
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

func downloadPacingPostRouteCount(c *config.Config) int {
	count := 0
	for _, server := range c.Servers {
		for _, location := range server.Locations {
			if location.DownloadPacingPost {
				count++
			}
		}
	}
	return count
}

func uploadPacingRouteCount(c *config.Config) int {
	count := 0
	for _, server := range c.Servers {
		for _, location := range server.Locations {
			if len(location.UploadPacingMethods) != 0 {
				count++
			}
		}
	}
	return count
}

// runtimeStatus inspects the parsed configuration and reports, per shipped
// capability, whether it is active and a short detail. The console renders this
// as the Status overview so an operator can see at a glance what the running
// build is doing without reading the raw TOML.
//
// INVARIANT (ADR 0004, GA criterion 9 in ADR 0003): every user-facing
// capability MUST appear here as a FeatureStatus row. This is the minimum
// "self-explanatory Console surface" that is part of every feature's Definition
// of Done — a feature is not done until an operator can see it is active from
// the Console. When you add a feature, add its row in the matching group below
// and assert it in TestStatusAPI; do not ship the feature without it.
func (s *Server) runtimeStatus(c *config.Config) []FeatureStatus {
	var (
		tlsServers           int
		mtlsServers          int
		acmeServers          int
		dnsACMEServers       int
		http3Servers         int
		h2cServers           int
		h2Servers            int
		trustedListeners     int
		trustedRanges        int
		sendTimeoutServers   int
		sendTimeoutLocations int
		openTrust            bool
		mimeLocs             int
		expiresLocs          int
		flushLocs            int
		staticLocs           int
		backendTLSPools      int
		backendTLSRoutes     int
		backendTLSInsecure   int
		backendTLSIdentities int
		proxyLocs            int
		websocketH3Upstreams int
		fastcgiLocs          int
		grpcProxy            int
		grpcTranscode        int
		authLocs             int
		requireCertLocs      int
		cacheLocs            int
		pluginLocs           int
		totalLocs            int
		quotaRoutes          int
		admissionRoutes      int
	)
	quotaPolicies := len(c.QuotaPolicies)
	admissionPolicies := len(c.AdmissionPolicies)
	trustedAddrs := map[string]bool{}
	for i := range c.Servers {
		srv := &c.Servers[i]
		if srv.SendTimeout > 0 {
			sendTimeoutServers++
		}
		if srv.TLS != nil && srv.TLS.Enabled {
			tlsServers++
			h2Servers++
			if srv.TLS.ClientAuth.Active() {
				mtlsServers++
			}
			if srv.TLS.ACME != nil && srv.TLS.ACME.Enabled {
				acmeServers++
				if srv.TLS.ACME.Challenge == "dns-01" && srv.TLS.ACME.DNSProvider == "rfc2136" {
					dnsACMEServers++
				}
			}
		}
		if srv.HTTP3 != nil && srv.HTTP3.Enabled {
			http3Servers++
		}
		if srv.H2C {
			h2cServers++
			if srv.TLS == nil || !srv.TLS.Enabled {
				h2Servers++
			}
		}
		if srv.ClientAddress != nil && len(srv.ClientAddress.TrustedProxies) > 0 {
			// Counted per listen address, not per block: the policy is
			// listener scoped and validation requires siblings to agree, so
			// counting blocks would multiply one policy by its vhosts.
			if !trustedAddrs[srv.Listen] {
				trustedAddrs[srv.Listen] = true
				trustedListeners++
				trustedRanges += len(srv.ClientAddress.TrustedProxies)
			}
			if trustsEveryClient(srv.ClientAddress.TrustedProxies) {
				openTrust = true
			}
		}
		for j := range srv.Locations {
			loc := &srv.Locations[j]
			if loc.QuotaPolicy != "" {
				quotaRoutes++
			}
			if loc.AdmissionPolicy != "" {
				admissionRoutes++
			}
			if loc.Expires != nil {
				expiresLocs++
			}
			if loc.Root != "" && (mimeConfigured(c.MIME) || mimeConfigured(srv.MIME) || mimeConfigured(loc.MIME)) {
				mimeLocs++
			}
			if loc.ProxyPass != "" && loc.ProxyBuffering != nil && !*loc.ProxyBuffering {
				flushLocs++
			}
			if loc.SendTimeout != nil && *loc.SendTimeout > 0 {
				sendTimeoutLocations++
			}
			totalLocs++
			switch {
			case loc.GRPCTranscode != nil:
				grpcTranscode++
			case loc.GRPC:
				grpcProxy++
			case loc.ProxyPass != "":
				proxyLocs++
			case loc.FastCGIPass != "" || loc.UWSGIPass != "":
				fastcgiLocs++
			case loc.Root != "":
				staticLocs++
			}
			if loc.Auth != nil {
				authLocs++
			}
			if loc.RequireClientCert {
				requireCertLocs++
			}
			if loc.Cache {
				cacheLocs++
			}
			if loc.Plugin != "" || len(loc.Plugins) > 0 {
				pluginLocs++
			}
			if b := loc.BackendTLS; b != nil {
				backendTLSRoutes++
				if b.InsecureSkipVerify {
					backendTLSInsecure++
				}
				if len(b.PeerIdentities) > 0 {
					backendTLSIdentities++
				}
			}
		}
	}

	var (
		healthPools, healthRequestPools, discoveryPools, affinityPools int
		outcomeRetryPools, outcomeCircuitPools                         int
		outcomeRouteOverrides, outcomeRouteDisables                    int
	)
	for i := range c.Servers {
		for j := range c.Servers[i].Locations {
			loc := &c.Servers[i].Locations[j]
			if r := loc.Resilience; r != nil && r.RetryOn != nil && config.LocationUsesHTTPProxy(*loc) {
				if len(*r.RetryOn) == 0 {
					outcomeRouteDisables++
				} else {
					outcomeRouteOverrides++
				}
			}
		}
	}
	affinityKeys := map[string]bool{}
	discoveryKinds := map[string]bool{}
	kubernetesEmptyPools := 0
	drainedMembers, drainedPools := 0, 0
	standbyMembers, standbyPools := 0, 0
	fallbackPools := 0
	for i := range c.Upstreams {
		up := &c.Upstreams[i]
		if up.FallbackUpstream != "" {
			fallbackPools++
		}
		drained, standby := 0, 0
		for _, server := range up.Servers {
			if server.Maintenance {
				drained++
			}
			if server.Backup {
				standby++
			}
		}
		if standby > 0 {
			standbyMembers += standby
			standbyPools++
		}
		if drained > 0 {
			drainedMembers += drained
			drainedPools++
		}
		if up.Resilience != nil {
			if len(up.Resilience.RetryOn) > 0 {
				outcomeRetryPools++
			}
			if len(up.Resilience.CircuitOn) > 0 {
				outcomeCircuitPools++
			}
		}
		if strings.TrimSpace(up.WebSocketUpstreamProtocol) == "http3" {
			websocketH3Upstreams++
		}
		if h := upstreamHashView(up); h != nil {
			affinityPools++
			affinityKeys[h.Key] = true
		}
		if b := up.BackendTLS; b != nil {
			backendTLSPools++
			if b.InsecureSkipVerify {
				backendTLSInsecure++
			}
			if len(b.PeerIdentities) > 0 {
				backendTLSIdentities++
			}
		}
		if up.HealthCheck != nil && up.HealthCheck.Enabled {
			healthPools++
			if (up.HealthCheck.Type == "http" && len(up.HealthCheck.Headers) > 0) || ((up.HealthCheck.Type == "http" || up.HealthCheck.Type == "grpc") && up.HealthCheck.Host != "") {
				healthRequestPools++
			}
		}
		if up.Discovery != nil {
			if t := strings.ToLower(strings.TrimSpace(up.Discovery.Type)); t != "" && t != "static" {
				discoveryPools++
				discoveryKinds[t] = true
				if k := up.Discovery.Kubernetes; t == "kubernetes" && k != nil && k.AuthoritativeEmpty {
					kubernetesEmptyPools++
				}
			}
		}
	}

	// Build the grouped rows. Detail strings stay abstract (counts and kinds).
	vhostDetail := ""
	if len(c.Servers) > 0 {
		vhostDetail = countUnit(len(c.Servers), "server block") + ", " + countUnit(totalLocs, "location")
	}

	cacheDetail := ""
	if c.Cache.Enabled {
		cacheDetail = "in-memory tier"
		if c.Cache.DiskPath != "" {
			cacheDetail += " + disk overflow"
		}
		if c.Cache.Lock {
			cacheDetail += "; fill lock"
		}
		if cacheLocs > 0 {
			cacheDetail += "; " + countUnit(cacheLocs, "location") + " opt-in"
		}
	}

	comprDetail := ""
	if c.Compression.IsEnabled() {
		enc := c.Compression.Encoders
		if len(enc) == 0 {
			enc = []string{"gzip"}
		}
		comprDetail = "encoders: " + strings.Join(enc, ", ")
	}

	rlDetail := ""
	if c.RateLimit.Enabled {
		key := c.RateLimit.Key
		if key == "" {
			key = "ip"
		}
		rlDetail = fmt.Sprintf("key=%s, rate=%d/s", key, c.RateLimit.Rate)
		if c.RateLimit.MaxConns > 0 {
			rlDetail += fmt.Sprintf(", max %d conns", c.RateLimit.MaxConns)
		}
	}

	trDetail := ""
	if c.Observability.Tracing.Enabled {
		exp := c.Observability.Tracing.Exporter
		if exp == "" {
			exp = "otlp-grpc"
		}
		trDetail = "exporter: " + exp
	}

	accessLogEnabled := c.Observability.AccessLog.IsEnabled()
	sinks := c.Observability.AccessLog.Sinks
	if sinks == nil {
		sinks = []string{"stdout"}
	}
	accessLogDetail := "disabled"
	if accessLogEnabled {
		accessLogDetail = "sinks: " + strings.Join(sinks, ", ")
	} else if len(sinks) > 0 {
		accessLogDetail += "; dormant sinks: " + strings.Join(sinks, ", ")
	}

	mtlsDetail := ""
	if mtlsServers > 0 {
		mtlsDetail = countUnit(mtlsServers, "server block")
		if requireCertLocs > 0 {
			mtlsDetail += "; " + countUnit(requireCertLocs, "location") + " require cert"
		}
	}

	discDetail := ""
	if discoveryPools > 0 {
		kinds := make([]string, 0, len(discoveryKinds))
		for k := range discoveryKinds {
			kinds = append(kinds, k)
		}
		sort.Strings(kinds)
		discDetail = countUnit(discoveryPools, "pool") + " (" + strings.Join(kinds, ", ") + ")"
		if kubernetesEmptyPools > 0 {
			discDetail += "; authoritative empty enabled on " + countUnit(kubernetesEmptyPools, "pool")
		}
	}

	// Secret references (${env:}/${file:}) resolved at load time; counted from
	// the unresolved config so the panel shows usage without exposing values.
	secretRefs := config.CountSecretRefs(c)

	// WAF detail reports the real distribution of effective enforcement modes
	// across protected locations, so the panel never claims a single global
	// mode that some locations do not actually run in. A mixed deployment shows
	// "3 locations: 2 block, 1 detect"; a uniform one collapses to a single
	// mode. CRS coverage is appended when any protected location enables it.
	//
	// The coverage counts come from wafDistribution, the same helper
	// projectSecurity uses, so this status row and the Security panel always
	// agree on the WAF mix.
	wd := wafDistribution(c)
	wafLocs := wd.Locations
	wafBlockLocs := wd.BlockLocs
	wafDetectLocs := wd.DetectLocs
	wafCRSLocs := wd.CRSLocs
	wafDetail := ""
	if wafLocs > 0 {
		modes := make([]string, 0, 2)
		if wafBlockLocs > 0 {
			modes = append(modes, fmt.Sprintf("%d block", wafBlockLocs))
		}
		if wafDetectLocs > 0 {
			modes = append(modes, fmt.Sprintf("%d detect", wafDetectLocs))
		}
		wafDetail = countUnit(wafLocs, "location")
		switch {
		case wafBlockLocs > 0 && wafDetectLocs > 0:
			// Mixed modes: spell out the split so an operator is not misled
			// into thinking every route blocks (or every route only detects).
			wafDetail += ": " + strings.Join(modes, ", ")
		case wafDetectLocs > 0:
			wafDetail += " (detect)"
		default:
			wafDetail += " (block)"
		}
		if wafCRSLocs > 0 {
			wafDetail += "; CRS on " + countUnit(wafCRSLocs, "location")
		}
	}

	// Trusted-proxy policy detail is bounded metadata only: how many listeners
	// declare a policy and how many ranges they cover. No address, prefix or
	// header value is ever projected.
	clientAddrDetail := ""
	if trustedListeners > 0 {
		clientAddrDetail = countUnit(trustedListeners, "listener") + ", " + countUnit(trustedRanges, "trusted range")
		if openTrust {
			clientAddrDetail += "; a range trusts every client"
		}
	}

	// Bounded counts only: how many pools and routes declare a policy, how many
	// pin an explicit peer identity, and how many disable verification. No
	// upstream name, host, certificate subject or file path is ever projected.
	backendTLSDetail := ""
	if total := backendTLSPools + backendTLSRoutes; total > 0 {
		parts := make([]string, 0, 3)
		if backendTLSPools > 0 {
			parts = append(parts, countUnit(backendTLSPools, "pool"))
		}
		if backendTLSRoutes > 0 {
			parts = append(parts, countUnit(backendTLSRoutes, "route"))
		}
		backendTLSDetail = strings.Join(parts, ", ")
		if backendTLSIdentities > 0 {
			backendTLSDetail += fmt.Sprintf("; %d with pinned peer identities", backendTLSIdentities)
		}
		if backendTLSInsecure > 0 {
			backendTLSDetail += fmt.Sprintf("; %d with verification disabled", backendTLSInsecure)
		}
	}

	quotaDetail := ""
	if quotaPolicies > 0 {
		quotaDetail = countUnit(quotaPolicies, "policy")
	}
	if quotaRoutes > 0 {
		if quotaDetail != "" {
			quotaDetail += "; "
		}
		quotaDetail += countUnit(quotaRoutes, "attached route")
	}
	admissionDetail := ""
	if admissionPolicies > 0 {
		admissionDetail = countUnit(admissionPolicies, "policy")
	}
	if admissionRoutes > 0 {
		if admissionDetail != "" {
			admissionDetail += "; "
		}
		admissionDetail += countUnit(admissionRoutes, "attached route")
	}
	pacingActive := c.DownloadPacing != nil && c.DownloadPacing.Enabled
	pacingDetail := "Shared eligible response-body budget; not network emission"
	if pacingActive {
		pacingDetail = fmt.Sprintf("%d bytes/s, %d-byte burst; eligible GET and POST on %d opted-in routes, not network emission",
			c.DownloadPacing.RateBytesPerSecond, c.DownloadPacing.BurstBytes, downloadPacingPostRouteCount(c))
	}
	if c.DownloadPacing != nil {
		pacingDetail += fmt.Sprintf("; %d configured hard-capped subpools, %d route bindings; lend-unused-capacity=%t",
			len(c.DownloadPacing.Subpools), pacingSubpoolBindingCount(c, true), c.DownloadPacing.LendUnusedCapacity)
	}
	if s.deps.DownloadPacingSnapshot != nil {
		pacing := s.deps.DownloadPacingSnapshot()
		pacingDetail += fmt.Sprintf("; waiting: %d, outstanding grants: %d; waits: %d, queue rejections: %d (since start)",
			pacing.Waiters, pacing.Outstanding, pacing.Waits, pacing.QueueRejected)
		pacingDetail += fmt.Sprintf("; available credit: %d bytes; POST admission refusals: %d (since start)",
			pacing.AvailableBytes, pacing.PostAdmissionRefusals)
	} else if pacingActive {
		pacingDetail += "; pacing activity unavailable"
	}

	uploadActive := c.UploadPacing != nil && c.UploadPacing.Enabled
	uploadDetail := "Independent request-body budget for opted-in POST, PUT and PATCH proxy routes"
	if uploadActive {
		uploadDetail = fmt.Sprintf("%d bytes/s, %d-byte burst; %s; stall %s, max duration %s",
			c.UploadPacing.RateBytesPerSecond, c.UploadPacing.BurstBytes, countUnit(uploadPacingRouteCount(c), "opted-in route"),
			c.UploadPacing.EffectiveReadStallTimeout(), c.UploadPacing.EffectiveMaxUploadDuration())
	}
	if c.UploadPacing != nil {
		uploadDetail += fmt.Sprintf("; %d configured hard-capped subpools, %d route bindings; lend-unused-capacity=%t",
			len(c.UploadPacing.Subpools), pacingSubpoolBindingCount(c, false), c.UploadPacing.LendUnusedCapacity)
	}
	if s.deps.UploadPacingSnapshot != nil {
		pacing := s.deps.UploadPacingSnapshot()
		uploadDetail += fmt.Sprintf("; waiting: %d, outstanding grants: %d; refusals: %d, timeouts: %d (since start)",
			pacing.Waiters, pacing.Outstanding, pacing.UploadRefusals, pacing.UploadFailures)
	} else if uploadActive {
		uploadDetail += "; pacing activity unavailable"
	}

	drainDetail := ""
	if drainedMembers > 0 {
		drainDetail = countUnit(drainedMembers, "member") + " in " + countUnit(drainedPools, "pool")
	}

	standbyDetail := ""
	if standbyMembers > 0 {
		standbyDetail = countUnit(standbyMembers, "member") + " in " + countUnit(standbyPools, "pool")
	}

	return []FeatureStatus{
		{Group: "Protocols", Name: "MCP HTTPS listener", Active: s.deps.MCPRunning != nil && s.deps.MCPRunning()},
		{Group: "Operations", Name: "Configuration diagnosis", Active: c.Admin.Enabled, Detail: "Native route, request, reload and client-facing TLS diagnosis via CLI, API and Console; route auth uses a stable route ID and observability:read; configured-source comparison requires diagnose:disk; an explicit local handshake requires diagnose:tls-check"},
		{Group: "Traffic", Name: "Virtual hosts", Active: len(c.Servers) > 0, Detail: vhostDetail},
		{Group: "Traffic", Name: "Downstream send timeout", Active: sendTimeoutServers+sendTimeoutLocations > 0, Detail: countUnit(sendTimeoutServers, "server default") + "; " + countUnit(sendTimeoutLocations, "location override")},
		{Group: "Traffic", Name: "Static MIME policy", Active: mimeLocs > 0, Detail: countDetailIf(mimeLocs, "static location")},
		{Group: "Traffic", Name: "Response expiration", Active: expiresLocs > 0, Detail: countDetailIf(expiresLocs, "location")},
		{Group: "Traffic", Name: "Immediate proxy flushing", Active: flushLocs > 0, Detail: countDetailIf(flushLocs, "proxy location")},
		{Group: "Traffic", Name: "Static file serving", Active: staticLocs > 0, Detail: countDetailIf(staticLocs, "location")},
		{Group: "Traffic", Name: "Reverse proxy", Active: proxyLocs > 0, Detail: countDetailIf(proxyLocs, "location")},
		{Group: "Traffic", Name: "FastCGI / uWSGI", Active: fastcgiLocs > 0, Detail: countDetailIf(fastcgiLocs, "location")},
		{Group: "Traffic", Name: "Response cache", Active: c.Cache.Enabled, Detail: cacheDetail},
		{Group: "Traffic", Name: "Compression", Active: c.Compression.IsEnabled(), Detail: comprDetail},
		{Group: "Traffic", Name: "Rate limiting", Active: c.RateLimit.Enabled, Detail: rlDetail},
		{Group: "Traffic", Name: "Download pacing", Active: pacingActive, Detail: pacingDetail},
		{Group: "Traffic", Name: "Upload pacing", Active: uploadActive, Detail: uploadDetail},
		{Group: "Traffic", Name: "Early admission", Active: admissionRoutes > 0, Detail: admissionDetail},
		{Group: "Traffic", Name: "Application quotas", Active: quotaRoutes > 0, Detail: quotaDetail},

		{Group: "Security", Name: "TLS", Active: tlsServers > 0, Detail: countDetailIf(tlsServers, "server block")},
		{Group: "Security", Name: "Mutual TLS (client certs)", Active: mtlsServers > 0, Detail: mtlsDetail},
		{Group: "Security", Name: "Automatic HTTPS (ACME)", Active: acmeServers > 0, Detail: countDetailIf(acmeServers, "server block")},
		{Group: "Security", Name: "ACME DNS-01 (RFC 2136)", Active: dnsACMEServers > 0, Detail: countDetailIf(dnsACMEServers, "server block")},
		{Group: "Security", Name: "Access control (auth)", Active: authLocs > 0, Detail: countDetailIf(authLocs, "location")},
		{Group: "Security", Name: "Web application firewall (WAF)", Active: wafLocs > 0, Detail: wafDetail},
		{Group: "Security", Name: "Trusted client address", Active: trustedListeners > 0, Detail: clientAddrDetail},
		{Group: "Security", Name: "Secret references", Active: secretRefs > 0, Detail: countDetailIf(secretRefs, "reference")},
		{Group: "Security", Name: "Admin transport security", Active: c.Admin.Enabled, Detail: adminTransportDetail(c.Admin)},
		{Group: "Security", Name: "Supported external admin API", Active: c.Admin.Enabled, Detail: externalAPIDetail(c.Admin)},

		{Group: "Protocols", Name: "HTTP/3 (QUIC)", Active: http3Servers > 0, Detail: countDetailIf(http3Servers, "server block")},
		{Group: "Protocols", Name: "Cleartext HTTP/2 (h2c)", Active: h2cServers > 0, Detail: countDetailIf(h2cServers, "server block")},
		{Group: "Protocols", Name: "WebSocket Extended CONNECT (HTTP/2)", Active: s.deps.HTTP2ExtendedConnectEnabled && h2Servers > 0, Detail: websocketH2Detail(s.deps.HTTP2ExtendedConnectEnabled, h2Servers)},
		{Group: "Protocols", Name: "WebSocket Extended CONNECT (HTTP/3)", Active: s.deps.HTTP3Compiled && http3Servers > 0, Detail: websocketH3Detail(s.deps.HTTP3Compiled, http3Servers)},
		{Group: "Protocols", Name: "gRPC transcoding", Active: grpcTranscode > 0, Detail: countDetailIf(grpcTranscode, "location")},
		{Group: "Protocols", Name: "gRPC passthrough", Active: grpcProxy > 0, Detail: countDetailIf(grpcProxy, "location")},
		{Group: "Protocols", Name: "L4 stream proxy", Active: len(c.Streams) > 0, Detail: countDetailIf(len(c.Streams), "listener")},

		{Group: "Upstreams", Name: "Upstream pools", Active: len(c.Upstreams) > 0, Detail: countDetailIf(len(c.Upstreams), "pool")},
		{Group: "Upstreams", Name: "Member maintenance", Active: drainedMembers > 0, Detail: drainDetail},
		{Group: "Upstreams", Name: "Bounded member drain", Active: s.deps.MemberDrain != nil && drainedMembers > 0, Detail: "Runtime-only observation or explicitly authorized termination; Apps member status is authoritative"},
		{Group: "Upstreams", Name: "Standby members", Active: standbyMembers > 0, Detail: standbyDetail},
		{Group: "Upstreams", Name: "Dynamic HTTP fallback", Active: fallbackPools > 0, Detail: countDetailIf(fallbackPools, "configured pool pair")},
		{Group: "Upstreams", Name: "Active health checks", Active: healthPools > 0, Detail: countDetailIf(healthPools, "pool")},
		{Group: "Upstreams", Name: "Health probe headers / Host", Active: healthRequestPools > 0, Detail: countDetailIf(healthRequestPools, "pool")},
		{Group: "Upstreams", Name: "WebSocket upstream HTTP/3", Active: s.deps.HTTP3Compiled && websocketH3Upstreams > 0, Detail: websocketH3UpstreamDetail(s.deps.HTTP3Compiled, websocketH3Upstreams)},
		{Group: "Upstreams", Name: "Backend TLS trust", Active: backendTLSPools+backendTLSRoutes > 0, Detail: backendTLSDetail},
		{Group: "Upstreams", Name: "Service discovery", Active: discoveryPools > 0, Detail: discDetail},
		{Group: "Upstreams", Name: "Consistent-hash affinity", Active: affinityPools > 0, Detail: affinityDetail(affinityPools, affinityKeys)},
		{Group: "Upstreams", Name: "Application outcome policy", Active: outcomeRetryPools+outcomeCircuitPools+outcomeRouteOverrides > 0, Detail: outcomePolicyDetail(outcomeRetryPools, outcomeCircuitPools, outcomeRouteOverrides, outcomeRouteDisables)},

		{Group: "Observability", Name: "Prometheus metrics", Active: s.deps.Metrics != nil, Detail: metricsDetail(s.deps.Metrics != nil)},
		{Group: "Observability", Name: "Per-route HTTP metrics", Active: s.deps.Metrics != nil && c.Observability.Metrics.RouteLabel, Detail: "Opt-in route IDs; restart required for collector dimensions"},
		{Group: "Observability", Name: "Distributed tracing", Active: c.Observability.Tracing.Enabled, Detail: trDetail},
		{Group: "Observability", Name: "Access log", Active: accessLogEnabled, Detail: accessLogDetail},
		{Group: "Observability", Name: "Backend dial-failure accounting", Active: s.deps.Metrics != nil, Detail: "counted and rate-limited per backend pool; see jul_stream_backend_dial_failures_total / jul_http_backend_dial_failures_total"},

		{Group: "Extensibility", Name: "WASM plugins", Active: len(c.Plugins) > 0, Detail: withPluginEngine(pluginDetail(len(c.Plugins), pluginV2Count(c.Plugins), pluginLocs), s.deps.PluginEngine)},
	}
}

func pacingSubpoolBindingCount(c *config.Config, download bool) int {
	count := 0
	for si := range c.Servers {
		for li := range c.Servers[si].Locations {
			loc := &c.Servers[si].Locations[li]
			bound := loc.UploadPacingSubpool
			if download {
				bound = loc.DownloadPacingSubpool
			}
			if bound != "" {
				count++
			}
		}
	}
	return count
}

// countDetailIf returns "<n> <unit>(s)" when n > 0, else an empty detail.
func countDetailIf(n int, unit string) string {
	if n <= 0 {
		return ""
	}
	return countUnit(n, unit)
}

func outcomePolicyDetail(retryPools, circuitPools, routeOverrides, routeDisables int) string {
	var parts []string
	if retryPools > 0 {
		parts = append(parts, countUnit(retryPools, "retry_on pool"))
	}
	if circuitPools > 0 {
		parts = append(parts, countUnit(circuitPools, "circuit_on pool"))
	}
	if routeOverrides > 0 {
		parts = append(parts, countUnit(routeOverrides, "route retry_on override"))
	}
	if routeDisables > 0 {
		parts = append(parts, countUnit(routeDisables, "route retry_on disable"))
	}
	return strings.Join(parts, "; ")
}

func websocketH2Detail(enabled bool, listeners int) string {
	if !enabled {
		return "inactive; set GODEBUG=http2xconnect=1 before startup and restart; data listeners only"
	}
	if listeners == 0 {
		return "startup switch enabled; no HTTP/2-capable data listener is configured"
	}
	return countUnit(listeners, "HTTP/2 data listener") + "; process-wide startup switch; restart required to change"
}

func websocketH3Detail(compiled bool, listeners int) string {
	if !compiled {
		return "unavailable in this build; build with -tags http3"
	}
	if listeners == 0 {
		return "available in this build; no HTTP/3 listener is configured"
	}
	return countUnit(listeners, "HTTP/3 listener") + "; Extended CONNECT is advertised by the HTTP/3 server"
}

func websocketH3UpstreamDetail(compiled bool, pools int) string {
	if !compiled {
		return "unavailable in this build; build with -tags http3"
	}
	if pools == 0 {
		return "available in this build; no HTTP/3 WebSocket upstream pool is configured"
	}
	return countUnit(pools, "HTTP/3 WebSocket upstream pool") + "; backend hop only; outbound UDP required"
}

// metricsDetail describes the Prometheus surface when it is wired.
//
// It names the transport requirement because /metrics requires metrics:read and
// is therefore inside ADR 0019 §28.1's gate: an operator whose scrape stopped
// working should be able to see why from the Status panel rather than from a
// 403 in a Prometheus log.
func metricsDetail(on bool) string {
	if on {
		return "exposed at /metrics; requires metrics:read, so scraping needs loopback or TLS"
	}
	return ""
}

// adminTransportDetail reports the transport posture of the admin listener as
// bounded metadata. It never projects the listen address itself, matching the
// rule the trusted-proxy and backend-TLS rows already follow: the panel says
// what the posture *is*, not what the configuration *says*.
func adminTransportDetail(a config.AdminConfig) string {
	switch {
	case !a.Enabled:
		return ""
	case adminListenerTerminatesTLS(a):
		return "TLS-terminated listener; remote administration is permitted on any address"
	case addrIsLoopback(a.Listen):
		return "loopback listener; cleartext is refused on any other address"
	default:
		return "plaintext non-loopback listener; every authenticated route is refused, /metrics included. Enable [admin.tls] or bind to loopback"
	}
}

// externalAPIDetail reports how much of the admin surface is a supported
// contract, so "is this endpoint stable?" has an answer visible from the
// Console rather than only from the generated document.
func externalAPIDetail(a config.AdminConfig) string {
	if !a.Enabled {
		return ""
	}
	return fmt.Sprintf("%s published in the %s contract; %s internal to the Console and not stable",
		countUnit(externalOperationCount, "operation"), apiVersionNamespace, countUnit(internalRouteCount, "route"))
}

// pluginV2Count counts declarations selecting jul-abi/v2.
func pluginV2Count(plugins map[string]config.PluginConfig) int {
	n := 0
	for _, p := range plugins {
		if config.EffectivePluginABI(p) == config.PluginABIV2 {
			n++
		}
	}
	return n
}

// pluginDetail summarizes declared plugins, how many use jul-abi/v2 (the
// response phase), and how many locations reference one.
func pluginDetail(declared, v2, locs int) string {
	if declared == 0 {
		return ""
	}
	d := countUnit(declared, "module")
	if v2 > 0 {
		d += fmt.Sprintf(" (%d %s)", v2, config.PluginABIV2)
	}
	if locs > 0 {
		d += "; " + countUnit(locs, "location")
	}
	return d
}

// withPluginEngine appends the process's WASM engine to a non-empty detail.
func withPluginEngine(detail, engine string) string {
	if detail == "" || engine == "" {
		return detail
	}
	return detail + "; engine: " + engine
}

func mimeConfigured(policy *config.MIMEConfig) bool {
	return policy != nil && (policy.Types != nil || policy.DefaultType != "")
}
