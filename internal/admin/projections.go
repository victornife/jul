// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

// This file contains the Console v2 projection builder functions that transform
// the in-memory config and runtime state into the typed JSON shapes defined in
// projection_types.go. Types live there; logic lives here.

import (
	"crypto/sha256"
	"fmt"
	"jul/internal/config"
	"jul/internal/server"
	"jul/internal/versionid"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

func projectServingRoutePacing(routes []RouteProjection, live server.LiveSnapshot) {
	if len(routes) == 0 || routes[0].BaseVersion == "" || live.RawConfig == nil || live.EffectiveConfig == nil || live.ListenersChanging ||
		routes[0].BaseVersion != server.CanonicalVersion(live.RawConfig) {
		return
	}
	cfg := live.EffectiveConfig
	for i := range routes {
		if i >= len(cfg.Servers) {
			return
		}
		for j := range routes[i].Locations {
			if j >= len(cfg.Servers[i].Locations) {
				break
			}
			loc := cfg.Servers[i].Locations[j]
			entry := &routes[i].Locations[j]
			entry.DownloadPacingServing = projectRoutePacing(cfg, loc, "download", cfg.DownloadPacing != nil && cfg.DownloadPacing.Enabled)
			entry.UploadPacingServing = projectRoutePacing(cfg, loc, "upload", cfg.UploadPacing != nil && cfg.UploadPacing.Enabled)
		}
	}
}

func projectRoutePacing(c *config.Config, loc config.LocationConfig, direction string, enabled bool) *RoutePacingProjection {
	if enabled {
		pool, methods := routePacingScope(c, loc, direction)
		methods = slices.DeleteFunc(methods, func(method string) bool {
			return method == "HEAD" || (method == "POST" && loc.Root != "")
		})
		if len(methods) != 0 {
			mode := "global"
			if pool != "" {
				mode = "named"
			}
			return &RoutePacingProjection{Mode: mode, Pool: pool, Methods: methods}
		}
	}
	return &RoutePacingProjection{Mode: "none"}
}

// ── Projection helpers ──────────────────────────────────────────────────────

func projectRoutes(c *config.Config) []RouteProjection {
	out := make([]RouteProjection, 0, len(c.Servers))
	ordinals := routeOrdinals(c)
	baseVersion := server.CanonicalVersion(c)
	for i := range c.Servers {
		srv := &c.Servers[i]
		rp := RouteProjection{
			Name:        srv.Name,
			BaseVersion: baseVersion,
			Listen:      srv.Listen,
			ServerNames: srv.ServerNames,
			H2C:         srv.H2C,
			Locations:   make([]LocationProjection, 0, len(srv.Locations)),
		}
		if srv.HTTP3 != nil && srv.HTTP3.Enabled {
			rp.HTTP3 = true
		}
		if srv.TLS != nil && srv.TLS.Enabled {
			tls := &TLSProjection{Enabled: true, MinVersion: srv.TLS.MinVersion}
			tls.ACME = srv.TLS.ACME != nil && srv.TLS.ACME.Enabled
			if srv.TLS.ClientAuth != nil && srv.TLS.ClientAuth.Active() {
				tls.ClientAuth = srv.TLS.ClientAuth.Mode
			}
			rp.TLS = tls
		}
		for j := range srv.Locations {
			loc := &srv.Locations[j]
			lp := LocationProjection{
				Index:                  j,
				Match:                  loc.Match.Path,
				Type:                   loc.Match.Type,
				MatchOrdinal:           ordinals[i][j],
				SelectorVersion:        routeSelectorVersion,
				RouteID:                routeID(loc),
				Predicates:             locationPredicateSummary(loc),
				Methods:                loc.Match.Methods,
				Auth:                   loc.Auth != nil,
				Cache:                  loc.Cache,
				RateLimit:              loc.RateLimit != nil && loc.RateLimit.Enabled,
				QuotaPolicy:            loc.QuotaPolicy,
				QuotaOperation:         loc.QuotaOperation,
				AdmissionPolicy:        loc.AdmissionPolicy,
				DownloadPacingPost:     loc.DownloadPacingPost,
				UploadPacingMethods:    append([]string(nil), loc.UploadPacingMethods...),
				UploadAdmissionTimeout: durationOverride(loc.UploadAdmissionTimeout),
				UploadReadStallTimeout: durationOverride(loc.UploadReadStallTimeout),
				UploadMaxDuration:      durationOverride(loc.UploadMaxDuration),
				DownloadPacingSubpool:  loc.DownloadPacingSubpool,
				UploadPacingSubpool:    loc.UploadPacingSubpool,
				Compression:            c.Compression.IsEnabled(),
				Secure:                 srv.TLS != nil && srv.TLS.Enabled,
				RequireClientCert:      loc.RequireClientCert,
				Withdrawn:              loc.Withdrawn,
			}
			if loc.RateLimit != nil {
				lp.RateLimitDetail = &RateLimitProjection{
					Enabled: loc.RateLimit.Enabled,
					Rate:    loc.RateLimit.Rate,
					Burst:   loc.RateLimit.Burst,
					Key:     loc.RateLimit.Key,
				}
			}
			switch {
			case loc.GRPCTranscode != nil:
				lp.Action = "grpc_transcode"
				lp.Target = loc.GRPCTranscode.Target
				tc := &TranscodeProjection{
					DescriptorSet:      loc.GRPCTranscode.DescriptorSet,
					UseReflection:      loc.GRPCTranscode.UseReflection,
					TLS:                loc.GRPCTranscode.TLS,
					PreserveProtoNames: loc.GRPCTranscode.PreserveNames,
					Streaming:          loc.GRPCTranscode.Streaming,
					StreamMode:         loc.GRPCTranscode.StreamMode,
				}
				if loc.GRPCTranscode.MaxMessageSize != 0 {
					tc.MaxMessageSize = loc.GRPCTranscode.MaxMessageSize.String()
				}
				lp.Transcode = tc
			case loc.GRPC:
				lp.Action = "grpc"
				lp.Target = loc.ProxyPass
			case loc.ProxyPass != "":
				lp.Action = "proxy"
				lp.Target = loc.ProxyPass
			case loc.FastCGIPass != "":
				lp.Action = "fastcgi"
				lp.Target = loc.FastCGIPass
			case loc.UWSGIPass != "":
				lp.Action = "uwsgi"
				lp.Target = loc.UWSGIPass
			case loc.Redirect != "":
				lp.Action = "redirect"
				lp.Target = loc.Redirect
			case loc.Deny:
				lp.Action = "deny"
			case loc.Root != "":
				lp.Action = "static"
				lp.Target = loc.Root
			case loc.Return != 0:
				lp.Action = "return"
				lp.Target = strconv.Itoa(loc.Return)
			case loc.Plugin != "":
				lp.Action = "plugin"
				lp.Target = loc.Plugin
			default:
				lp.Action = "unknown"
			}
			lp.Upstream = config.ResolveLocationUpstreamName(c, *loc)
			if loc.WAF != nil {
				lp.WAF = &LocationWAFState{
					Enabled:           loc.WAF.Enabled,
					Mode:              wafModeOrDefault(loc.WAF.Mode),
					CRSEnabled:        loc.WAF.CRSEnabled,
					BlockStatus:       loc.WAF.BlockStatus,
					Paranoia:          loc.WAF.Paranoia,
					BlockingParanoia:  loc.WAF.BlockingParanoia,
					DetectionParanoia: loc.WAF.DetectionParanoia,
					Exceptions:        append([]config.WAFException(nil), loc.WAF.Exceptions...),
					RequestBodyLimit:  wafBodyLimitStr(loc.WAF.RequestBodyLimit),
					ResponseBodyCheck: loc.WAF.ResponseBodyCheck,
					DirectivesFiles:   loc.WAF.DirectivesFiles,
					InlineRules:       loc.WAF.InlineRules,
				}
			}
			if loc.Auth != nil {
				lp.AuthDetail = locationAuthState(loc.Auth)
			}
			lp.ResponseHeaders = len(loc.ResponseHeaders) > 0
			if loc.CORS != nil {
				cs := &LocationCORSState{
					Enabled:          loc.CORS.Enabled,
					AllowedOrigins:   loc.CORS.AllowedOrigins,
					AllowedMethods:   loc.CORS.AllowedMethods,
					AllowedHeaders:   loc.CORS.AllowedHeaders,
					ExposedHeaders:   loc.CORS.ExposedHeaders,
					AllowCredentials: loc.CORS.AllowCredentials,
				}
				if loc.CORS.MaxAge != nil {
					cs.MaxAge = loc.CORS.MaxAge.Std().String()
				}
				lp.CORS = cs
			}
			if loc.Sharing != nil && !config.ContainsSecretRef(loc.Sharing.Mode) {
				sh := &LocationSharingState{
					Mode: loc.Sharing.Mode,
				}
				if lbl := loc.Sharing.AudienceLabelValue(); lbl != "" && !config.ContainsSecretRef(lbl) {
					sh.AudienceLabel = lbl
				}
				if enf := loc.Sharing.ExternalEnforcerValue(); enf != "" && !config.ContainsSecretRef(enf) {
					sh.ExternalEnforcer = enf
				}
				lp.Sharing = sh
			}
			lp.CachePolicy, lp.CacheEffective = projectLocationCachePolicy(c, loc, lp.Action)
			lp.Warnings = locationWarnings(c, srv, loc, &lp)
			rp.Locations = append(rp.Locations, lp)
		}
		out = append(out, rp)
	}
	return out
}

func projectLocationCachePolicy(c *config.Config, loc *config.LocationConfig, action string) (*LocationCachePolicyState, *LocationCacheEffectiveState) {
	var state *LocationCachePolicyState
	cp := loc.CachePolicy
	if cp != nil {
		state = &LocationCachePolicyState{
			BypassAnyCookie: cp.BypassAnyCookie,
			ReloadPolicy:    strings.ToLower(strings.TrimSpace(cp.ReloadPolicy)),
		}
		if len(cp.BypassCookies) > 0 {
			state.BypassCookies = append([]string(nil), cp.BypassCookies...)
		}
		if cp.DefaultTTL != nil {
			s := cp.DefaultTTL.Std().String()
			state.DefaultTTL = &s
		}
		if cp.MaxTTL != nil {
			s := cp.MaxTTL.Std().String()
			state.MaxTTL = &s
		}
		if cp.StaleWhileRevalidate != nil {
			s := cp.StaleWhileRevalidate.Std().String()
			state.StaleWhileRevalidate = &s
		}
		if cp.StaleIfError != nil {
			s := cp.StaleIfError.Std().String()
			state.StaleIfError = &s
		}
	}
	cacheableAction := action == "proxy" || action == "fastcgi" || action == "uwsgi" || action == "plugin"
	if !cacheableAction && !loc.Cache && cp == nil {
		return state, nil
	}
	globalReload := "retain"
	if strings.EqualFold(strings.TrimSpace(c.Cache.ReloadPolicy), "invalidate") {
		globalReload = "invalidate"
	}
	eff := &LocationCacheEffectiveState{
		GlobalEnabled:        c.Cache.Enabled,
		DefaultTTL:           c.Cache.DefaultTTL.Std().String(),
		DefaultTTLSource:     "inherited_global",
		MaxTTLSource:         "none",
		StaleWhileRevalidate: c.Cache.StaleWhileRevalidate.Std().String(),
		SWRSource:            "inherited_global",
		StaleIfError:         c.Cache.StaleIfError.Std().String(),
		SIESource:            "inherited_global",
		BypassMode:           "none",
		ReloadPolicy:         globalReload,
		ReloadPolicySource:   "inherited_global",
		LockEnabled:          c.Cache.Lock,
		RangeEnabled:         c.Cache.RangeEnabled,
		DiskEnabled:          strings.TrimSpace(c.Cache.DiskPath) != "",
	}
	if c.Cache.MemoryMaxSize > 0 {
		eff.MemoryMaxSize = c.Cache.MemoryMaxSize.String()
	}
	if c.Cache.MaxEntrySize > 0 {
		eff.MaxEntrySize = c.Cache.MaxEntrySize.String()
	} else if c.Cache.MemoryMaxSize > 0 {
		eff.MaxEntrySize = c.Cache.MemoryMaxSize.String()
	}
	if cp != nil {
		if cp.DefaultTTL != nil {
			eff.DefaultTTL = cp.DefaultTTL.Std().String()
			if cp.DefaultTTL.Std() == 0 {
				eff.DefaultTTLSource = "explicit_zero"
			} else {
				eff.DefaultTTLSource = "route_override"
			}
		}
		if cp.MaxTTL != nil {
			eff.MaxTTL = cp.MaxTTL.Std().String()
			if cp.MaxTTL.Std() == 0 {
				eff.MaxTTLSource = "explicit_zero"
			} else {
				eff.MaxTTLSource = "route_cap"
			}
			// If default_ttl was inherited from global and exceeds the route max_ttl cap,
			// reflect the capped effective default_ttl.
			if cp.DefaultTTL == nil && c.Cache.DefaultTTL > *cp.MaxTTL {
				eff.DefaultTTL = cp.MaxTTL.Std().String()
				eff.DefaultTTLSource = "capped_by_route_max_ttl"
			}
		}
		if cp.StaleWhileRevalidate != nil {
			eff.StaleWhileRevalidate = cp.StaleWhileRevalidate.Std().String()
			if cp.StaleWhileRevalidate.Std() == 0 {
				eff.SWRSource = "explicit_zero"
			} else {
				eff.SWRSource = "route_override"
			}
		}
		if cp.StaleIfError != nil {
			eff.StaleIfError = cp.StaleIfError.Std().String()
			if cp.StaleIfError.Std() == 0 {
				eff.SIESource = "explicit_zero"
			} else {
				eff.SIESource = "route_override"
			}
		}
		switch {
		case cp.BypassAnyCookie:
			eff.BypassMode = "any_cookie"
		case len(cp.BypassCookies) > 0:
			eff.BypassMode = "selected_cookies"
			eff.BypassCookies = append([]string(nil), cp.BypassCookies...)
		}
		if rp := strings.ToLower(strings.TrimSpace(cp.ReloadPolicy)); rp == "retain" || rp == "invalidate" {
			eff.ReloadPolicy = rp
			eff.ReloadPolicySource = "route_override"
		}
	}
	return state, eff
}

// upstreamRef extracts the upstream pool name a proxied target references. A
// proxy_pass of "http://<name>" without a port and without a dotted host is
// treated as an upstream reference; concrete host:port targets return "".
func upstreamRef(target, action string) string {
	if action != "proxy" && action != "grpc" {
		return ""
	}
	host := target
	if i := strings.Index(host, "://"); i >= 0 {
		host = host[i+3:]
	}
	if i := strings.IndexAny(host, "/"); i >= 0 {
		host = host[:i]
	}
	// A bare name (no port, no dot, not an IP) references an upstream pool.
	if host == "" || strings.Contains(host, ":") || strings.Contains(host, ".") {
		return ""
	}
	return host
}

// locationWarnings collects likely-misconfiguration notes for a location so the
// operator sees them before editing (Milestone 2.1 acceptance criteria).
func locationWarnings(c *config.Config, srv *config.ServerConfig, loc *config.LocationConfig, lp *LocationProjection) []string {
	var w []string
	if loc.Cache && !c.Cache.Enabled {
		w = append(w, "Cache is toggled on for this route, but the global [cache] block is disabled.")
	}
	if loc.CachePolicy != nil && !loc.Cache {
		w = append(w, "A route cache_policy is configured, but cache = false on this route so the policy is currently dormant.")
	}
	if lp.RateLimit && !c.RateLimit.Enabled && (loc.RateLimit == nil || loc.RateLimit.Rate <= 0) {
		w = append(w, "Rate limiting is referenced but no rate is configured.")
	}
	if loc.RequireClientCert && (srv.TLS == nil || srv.TLS.ClientAuth == nil || !srv.TLS.ClientAuth.Active()) {
		w = append(w, "This route requires a client certificate, but the server block does not enable mutual TLS.")
	}
	if up := upstreamRef(lp.Target, lp.Action); up != "" {
		found := false
		for i := range c.Upstreams {
			if c.Upstreams[i].Name == up {
				found = true
				break
			}
		}
		if !found {
			w = append(w, "This route proxies to upstream \""+up+"\", which is not defined.")
		}
	}
	return w
}

func backendProjectionKey(network, address string) string {
	// Network was added as a bounded projection field by #407. Tests and any
	// in-process callers built against the previous shape may still construct a
	// status with an empty network; the historical backend kind was TCP.
	if network == "" {
		network = "tcp"
	}
	return network + "\x00" + address
}

// indexLiveBackends combines the same configured member across serving schemes.
// Drain completion is per member: a zero from one scheme must not hide work
// on another. Divergent states are unknown in this name-scoped view.
func indexLiveBackends(backends []BackendStatus) map[string]BackendStatus {
	out := make(map[string]BackendStatus, len(backends))
	for _, b := range backends {
		key := backendProjectionKey(b.Network, b.Address)
		if prev, ok := out[key]; ok {
			b.Inflight += prev.Inflight
			if b.State != prev.State {
				b.State = ""
			}
			if b.Weight != prev.Weight {
				b.Weight = 0
			}
		}
		out[key] = b
	}
	return out
}

func configuredBackendIdentity(raw string) (network, address string) {
	if strings.HasPrefix(raw, "unix:") {
		return "unix", strings.TrimPrefix(raw, "unix:")
	}
	return "tcp", raw
}

func projectApps(c *config.Config, live map[string]UpstreamStatus) []AppProjection {
	routesByUpstream := routesUsingUpstreams(c)
	fallbackFor := make(map[string]string)
	for _, up := range c.Upstreams {
		if up.FallbackUpstream != "" {
			fallbackFor[up.FallbackUpstream] = up.Name
		}
	}
	out := make([]AppProjection, 0, len(c.Upstreams))
	for i := range c.Upstreams {
		up := &c.Upstreams[i]
		ap := AppProjection{
			WebSocketUpstreamProtocol: strings.TrimSpace(up.WebSocketUpstreamProtocol),
			Name:                      up.Name,
			Strategy:                  up.Strategy,
			Hash:                      upstreamHashView(up),
			Backends:                  make([]BackendProjection, 0, len(up.Servers)),
			MaxFails:                  up.CircuitMaxFails(),
			RoutesUsing:               routesByUpstream[up.Name],
			FallbackFor:               fallbackFor[up.Name],
		}
		if d := up.CircuitFailTimeout(); d > 0 {
			ap.FailTimeout = d.String()
		}
		if up.HealthCheck != nil {
			ap.HealthCheck = up.HealthCheck.Enabled
			if up.HealthCheck.Enabled {
				ap.HealthCheckType = up.HealthCheck.Type
				ap.HealthCheckPath = up.HealthCheck.Path
				ap.HealthCheckHost = up.HealthCheck.Host
				ap.HealthCheckHeaderCount = len(up.HealthCheck.Headers)
				if up.HealthCheck.Interval > 0 {
					ap.HealthCheckIntvl = string(mustMarshal(up.HealthCheck.Interval.MarshalText()))
				}
				if up.HealthCheck.Timeout > 0 {
					ap.HealthCheckTimeout = string(mustMarshal(up.HealthCheck.Timeout.MarshalText()))
				}
				ap.HealthCheckHealthyThr = up.HealthCheck.HealthyThreshold
				ap.HealthCheckUnhealthyThr = up.HealthCheck.UnhealthyThreshold
				if len(up.HealthCheck.ExpectStatus) > 0 {
					ap.HealthCheckExpectStatus = append([]int(nil), up.HealthCheck.ExpectStatus...)
				}
				ap.HealthCheckExpectBody = up.HealthCheck.ExpectBody
				ap.HealthCheckService = up.HealthCheck.Service
			}
		}
		if up.Discovery != nil {
			ap.Discovery = up.Discovery.Type
			ap.DiscoveryTarget = up.Discovery.Target
			if up.Discovery.Refresh > 0 {
				ap.DiscoveryRefresh = string(mustMarshal(up.Discovery.Refresh.MarshalText()))
			}
			if up.Discovery.Consul != nil {
				cd := up.Discovery.Consul
				ap.DiscoveryConsul = &ConsulDiscoveryView{
					Address:     cd.Address,
					Service:     cd.Service,
					Tag:         cd.Tag,
					Datacenter:  cd.Datacenter,
					PassingOnly: cd.PassingOnly,
					HasToken:    strings.TrimSpace(cd.Token) != "",
				}
			}
			if up.Discovery.Kubernetes != nil {
				kd := up.Discovery.Kubernetes
				ap.DiscoveryKubernetes = &K8sDiscoveryView{
					Namespace:             kd.Namespace,
					Service:               kd.Service,
					Port:                  kd.Port,
					AuthoritativeEmpty:    kd.AuthoritativeEmpty,
					APIServer:             kd.APIServer,
					CAFile:                kd.CAFile,
					InsecureSkipTLSVerify: kd.InsecureSkipTLSVerify,
					HasToken:              strings.TrimSpace(kd.Token) != "",
				}
			}
		}
		livePool := live[up.Name]
		ap.ServingDiscovery = livePool.ServingDiscovery
		ap.ServingGroup = livePool.ServingGroup
		ap.FallbackUpstream = up.FallbackUpstream
		if livePool.Fallback != nil && livePool.Fallback.Upstream == up.FallbackUpstream {
			ap.Fallback = livePool.Fallback
		}
		liveMap := indexLiveBackends(livePool.Backends)
		seen := make(map[string]bool, len(up.Servers))
		for _, b := range up.Servers {
			network, address := configuredBackendIdentity(b.Address)
			key := backendProjectionKey(network, address)
			seen[key] = true
			bp := BackendProjection{Address: b.Address, Network: network, Weight: b.Weight, Backup: b.Backup}
			if lb, ok := liveMap[key]; ok {
				bp.State = lb.State
				bp.Inflight = &lb.Inflight
			}
			ap.Backends = append(ap.Backends, bp)
		}
		// Discovery-only upstreams have no static servers; include live backends
		// discovered from Consul, Kubernetes, DNS, etc. so the console reflects
		// the actual pool contents.
		for _, b := range livePool.Backends {
			if seen[backendProjectionKey(b.Network, b.Address)] {
				continue
			}
			network := b.Network
			if network == "" {
				network = "tcp"
			}
			bp := BackendProjection{Address: b.Address, Network: network, Weight: b.Weight}
			bp.State = b.State
			bp.Inflight = &b.Inflight
			ap.Backends = append(ap.Backends, bp)
		}
		ap.Verdict = poolVerdict(ap.Backends, ap.ServingGroup)
		ap.Warnings = appWarnings(up)
		out = append(out, ap)
	}
	return out
}

// routesUsingUpstreams maps each upstream pool name to the list of route
// match patterns that proxy to it, so the App detail view can show which
// routes depend on an app (Milestone 2.4 acceptance criterion).
func routesUsingUpstreams(c *config.Config) map[string][]string {
	out := map[string][]string{}
	for i := range c.Servers {
		srv := &c.Servers[i]
		for j := range srv.Locations {
			loc := &srv.Locations[j]
			action := "proxy"
			if loc.GRPC {
				action = "grpc"
			}
			if name := upstreamRef(loc.ProxyPass, action); name != "" {
				label := srv.Listen + " " + loc.Match.Path
				out[name] = append(out[name], strings.TrimSpace(label))
			}
		}
	}
	return out
}

// appWarnings collects likely-misconfiguration notes for an upstream pool.
func appWarnings(up *config.UpstreamConfig) []string {
	var w []string
	hasDiscovery := up.Discovery != nil && up.Discovery.Type != "" && up.Discovery.Type != "static"
	if len(up.Servers) == 0 && !hasDiscovery {
		w = append(w, "This app has no backends and no discovery source configured.")
	}
	if up.HealthCheck != nil && up.HealthCheck.Enabled && up.HealthCheck.Type == "http" && up.HealthCheck.Path == "" {
		w = append(w, "HTTP health checks are enabled but no probe path is set.")
	}
	return w
}

func projectTLS(c, effective *config.Config, live []CertStatus) []CertProjection {
	now := time.Now().UTC()
	liveMap := make(map[string]CertStatus, len(live))
	for _, cs := range live {
		for _, sn := range cs.ServerNames {
			key := cs.Listen + "\x00" + sn
			if existing, ok := liveMap[key]; !ok || existing.NotAfter.IsZero() {
				liveMap[key] = cs
			}
		}
	}

	certs := make([]CertProjection, 0)
	for i := range c.Servers {
		srv := &c.Servers[i]
		if srv.TLS == nil || !srv.TLS.Enabled {
			continue
		}
		cp := CertProjection{
			Listen:      srv.Listen,
			ServerNames: srv.ServerNames,
		}
		if srv.TLS.ACME != nil && srv.TLS.ACME.Enabled {
			cp.Source = "acme"
		} else {
			cp.Source = "file"
		}
		// Merge live metadata when available.
		lookup := &effective.Servers[i]
		for _, sn := range lookup.ServerNames {
			l, ok := liveMap[lookup.Listen+"\x00"+sn]
			if !ok {
				l, ok = liveMap["\x00"+sn]
			}
			if ok {
				if l.State != "" {
					cp.State = l.State
				}
				if cp.Issuer == "" {
					cp.Issuer = l.Issuer
				}
				if !l.NotAfter.IsZero() {
					cp.NotAfter = l.NotAfter.UTC().Format(time.RFC3339)
					days := int(math.Round(l.NotAfter.Sub(now).Hours() / 24))
					if l.NotAfter.Before(now) && days == 0 {
						days = -1
					}
					cp.DaysLeft = &days
				}
				if l.Error != "" {
					cp.Error = l.Error
				}
				if len(l.Variants) != 0 {
					cp.Variants = make([]CertVariantProjection, 0, len(l.Variants))
					for _, variant := range l.Variants {
						projected := CertVariantProjection{
							Algorithm: variant.Algorithm, State: variant.State, Error: variant.Error, CleanupWarning: variant.CleanupWarning,
						}
						if variant.NotAfter != nil {
							projected.NotAfter = variant.NotAfter.UTC().Format(time.RFC3339)
						}
						cp.Variants = append(cp.Variants, projected)
					}
				}
			}
		}
		certs = append(certs, cp)
	}
	return certs
}

func projectCertRisk(certs []CertProjection) *CertRiskProjection {
	if len(certs) == 0 {
		return nil
	}
	cr := CertRiskProjection{Count: len(certs)}
	for _, cp := range certs {
		if cp.NotAfter != "" && cp.DaysLeft != nil {
			// Live metadata available — days_left is authoritative.
			if *cp.DaysLeft < 0 {
				cr.Expired++
			} else if *cp.DaysLeft <= 7 {
				cr.ExpiringSoon++
			}
		}
		if cp.Error != "" || cp.NotAfter == "" {
			// Missing live metadata and renewal failures are both operator risks.
			cr.Errors++
		}
	}
	var details []string
	if cr.Expired > 0 {
		details = append(details, fmt.Sprintf("%d expired", cr.Expired))
	}
	if cr.ExpiringSoon > 0 {
		details = append(details, fmt.Sprintf("%d expiring ≤ 7d", cr.ExpiringSoon))
	}
	if cr.Errors > 0 {
		details = append(details, fmt.Sprintf("%d with errors or missing expiry data", cr.Errors))
	}
	if len(details) == 0 {
		cr.Details = "all certs valid"
	} else {
		cr.Details = strings.Join(details, ", ")
	}
	return &cr
}

func projectSecurity(c *config.Config, wafCompiled bool) SecurityProjection {
	return projectSecurityWithVersions(c, wafCompiled, nil)
}

func projectSecurityWithVersions(c *config.Config, wafCompiled bool, versions *versionid.Context) SecurityProjection {
	sp := SecurityProjection{
		WAFCompiled: wafCompiled,
		BaseVersion: server.CanonicalVersion(c),
	}
	ordinals := routeOrdinals(c)
	countBackendTLS := func(b *config.BackendTLSConfig) {
		if b == nil {
			return
		}
		sp.BackendTLSPolicies++
		if b.InsecureSkipVerify {
			sp.BackendTLSInsecure++
		}
	}
	for i := range c.Upstreams {
		countBackendTLS(c.Upstreams[i].BackendTLS)
		// Boundary F bypasses are counted alongside backend ones: both turn a
		// verified connection into an unverified one. The count is bounded and
		// carries no provider or upstream name.
		d := c.Upstreams[i].Discovery
		if d == nil {
			continue
		}
		if k := d.Kubernetes; k != nil && k.InsecureSkipTLSVerify {
			sp.DiscoveryInsecure++
		}
		if cs := d.Consul; cs != nil && cs.TLS != nil && cs.TLS.InsecureSkipVerify {
			sp.DiscoveryInsecure++
		}
	}
	for i := range c.Servers {
		srv := &c.Servers[i]
		if srv.TLS != nil && srv.TLS.ClientAuth != nil && srv.TLS.ClientAuth.Mode != "" && srv.TLS.ClientAuth.Mode != "none" {
			sp.ClientAuth = srv.TLS.ClientAuth.Mode
		}
		if srv.ClientMaxBodySize > 0 {
			sp.BodyLimit = fmt.Sprintf("%d", srv.ClientMaxBodySize)
		}
		for j := range srv.Locations {
			loc := &srv.Locations[j]
			ord := ordinals[i][j]
			if loc.Auth != nil {
				sp.AuthEnabled = true
			}
			if loc.RequireClientCert {
				sp.RequireCertCount++
			}
			countBackendTLS(loc.BackendTLS)
			var routeID string
			if loc.RouteID != nil {
				routeID = *loc.RouteID
			}
			routeScope := "unprotected"
			routeEnabled := false
			if loc.WAF != nil {
				routeScope = "override"
				routeEnabled = loc.WAF.Enabled
			} else if c.WAF.Enabled {
				routeScope = "global"
				routeEnabled = true
			}
			matchType := loc.Match.Type
			if matchType == "" {
				matchType = "prefix"
			}
			sp.WAFRoutes = append(sp.WAFRoutes, WAFEditableRouteProjection{
				RouteID:             routeID,
				Listen:              srv.Listen,
				ServerNames:         append([]string(nil), srv.ServerNames...),
				MatchType:           matchType,
				Path:                loc.Match.Path,
				MatchOrdinal:        ord,
				SelectorVersion:     routeSelectorVersion,
				Methods:             append([]string(nil), loc.Match.Methods...),
				Predicates:          locationPredicateSummary(loc),
				CanonicalPredicates: versions.RoutePredicates(loc.Match),
				Scope:               routeScope,
				Enabled:             routeEnabled,
			})
			// A non-nil loc.WAF is a per-location override that replaces the
			// global policy for this location, so disclose it explicitly.
			if loc.WAF != nil {
				sp.LocationWAFs = append(sp.LocationWAFs, LocationWAFProjection{
					RouteID:             routeID,
					Listen:              srv.Listen,
					ServerNames:         srv.ServerNames,
					MatchType:           loc.Match.Type,
					Path:                loc.Match.Path,
					MatchOrdinal:        ord,
					SelectorVersion:     routeSelectorVersion,
					Methods:             append([]string(nil), loc.Match.Methods...),
					Predicates:          locationPredicateSummary(loc),
					CanonicalPredicates: versions.RoutePredicates(loc.Match),
					Enabled:             loc.WAF.Enabled,
					Mode:                wafModeOrDefault(loc.WAF.Mode),
					CRSEnabled:          loc.WAF.CRSEnabled,
					BlockStatus:         loc.WAF.BlockStatus,
					Paranoia:            loc.WAF.Paranoia,
					BlockingParanoia:    loc.WAF.BlockingParanoia,
					DetectionParanoia:   loc.WAF.DetectionParanoia,
					Exceptions:          append([]config.WAFException(nil), loc.WAF.Exceptions...),
					RequestBodyLimit:    wafBodyLimitStr(loc.WAF.RequestBodyLimit),
					ResponseBodyCheck:   loc.WAF.ResponseBodyCheck,
					DirectivesFiles:     loc.WAF.DirectivesFiles,
					InlineRules:         loc.WAF.InlineRules,
				})
			}
		}
	}
	// WAF coverage across all locations, shared with runtimeStatus so the
	// Security panel and the Overview status row can never disagree.
	d := wafDistribution(c)
	sp.WAFEnabled = d.Locations > 0
	sp.WAFLocations = d.Locations
	sp.WAFMode = d.FirstMode
	sp.WAFBlockLocs = d.BlockLocs
	sp.WAFDetectLocs = d.DetectLocs
	sp.WAFCRSLocs = d.CRSLocs
	// The global [waf] policy verbatim, so the guided WAF editor seeds from the
	// real configuration instead of clobbering unshown fields on save.
	g := c.WAF
	sp.WAFGlobalEnabled = g.Enabled
	sp.WAFGlobalMode = g.Mode
	sp.WAFBlockStatus = g.BlockStatus
	sp.WAFCRSEnabled = g.CRSEnabled
	sp.WAFParanoia = g.Paranoia
	sp.WAFBlockingParanoia = g.BlockingParanoia
	sp.WAFDetectionParanoia = g.DetectionParanoia
	sp.WAFExceptions = append([]config.WAFException(nil), g.Exceptions...)
	sp.WAFResponseBodyCheck = g.ResponseBodyCheck
	sp.WAFDirectivesFiles = g.DirectivesFiles
	sp.WAFInlineRules = g.InlineRules
	if g.RequestBodyLimit > 0 {
		if b, err := g.RequestBodyLimit.MarshalText(); err == nil {
			sp.WAFRequestBodyLimit = string(b)
		}
	}
	sp.SecretRefs = config.CountSecretRefs(c)
	// Outbound egress allow-list posture (P4-01). Counts only; the recent-blocked
	// breakdown is overlaid from the running process by the HTTP handler.
	sp.Egress = EgressProjection{
		Enabled:        c.Egress.Enabled,
		AllowRuleCount: countEgressAllow(c.Egress.Allow),
	}
	// Default posture: serving == persisted. The HTTP handler overlays the real
	// installed (serving) snapshot; this default keeps the pure projection
	// self-contained for callers/tests without a live server.
	persisted := rbacStatusFromAdmin(c.Admin)
	sp.RBAC = RBACPostureProjection{Serving: persisted, Persisted: persisted}
	return sp
}

// countEgressAllow counts the non-blank [egress].allow entries for the Security
// panel without inspecting or exposing any destination.
func countEgressAllow(allow []string) int {
	n := 0
	for _, a := range allow {
		if strings.TrimSpace(a) != "" {
			n++
		}
	}
	return n
}

// projectRBAC summarises the admin RBAC posture for the Security/Overview
// surfaces. It exposes only counts and booleans derived from the effective
// [admin] configuration and never any credential, token ID, or hash.
func projectRBAC(c *config.Config) RBACStatusProjection {
	return rbacStatusFromAdmin(c.Admin)
}

// rbacStatusFromAdmin builds the secret-free RBAC status from an admin config.
func rbacStatusFromAdmin(a config.AdminConfig) RBACStatusProjection {
	return RBACStatusProjection{
		Enabled:           a.RBAC.Enabled,
		PrincipalCount:    len(a.RBAC.Principals),
		RoleCount:         len(a.RBAC.Roles),
		LegacyTokenActive: strings.TrimSpace(a.Token) != "",
	}
}

// rbacPosture reports the serving vs persisted RBAC authentication posture.
// Serving is derived from the installed authentication snapshot — what the
// admin API actually enforces right now — while persisted reflects the on-disk
// configuration. Pending is true when a staged change has not yet been
// installed, so the Security panel never presents a staged policy as active
// (N-03).
func (s *Server) rbacPosture(persisted *config.Config) RBACPostureProjection {
	snap := s.currentAuth()
	serving := rbacStatusFromAdmin(snap.cfg)
	serving.Generation = rbacAuthSignature(snap.cfg)
	persistedStatus := rbacStatusFromAdmin(persisted.Admin)
	persistedStatus.Generation = rbacAuthSignature(persisted.Admin)
	return RBACPostureProjection{
		Serving:   serving,
		Persisted: persistedStatus,
		Pending:   serving.Generation != persistedStatus.Generation,
	}
}

// rbacAuthSignature is a deterministic, secret-free digest of the
// authentication-relevant admin configuration: whether the admin API and RBAC
// are enabled, the default role, each role's permission set, and each
// principal's role/disabled/expiry plus token PRESENCE (never the value). It is
// used only to detect whether the serving snapshot differs from the persisted
// config (N-03); excluding token values keeps it robust to secret-reference
// expansion and free of any credential material.
func rbacAuthSignature(a config.AdminConfig) string {
	h := sha256.New()
	field := func(v string) { _, _ = h.Write([]byte(v)); _, _ = h.Write([]byte{0}) }
	field(strconv.FormatBool(a.Enabled))
	field(strconv.FormatBool(strings.TrimSpace(a.Token) != ""))
	field(strconv.FormatBool(a.RBAC.Enabled))
	field(a.RBAC.DefaultRole)
	roles := append([]config.AdminRole(nil), a.RBAC.Roles...)
	sort.Slice(roles, func(i, j int) bool { return roles[i].Name < roles[j].Name })
	for _, r := range roles {
		field("role")
		field(r.Name)
		for _, p := range rbacSortedUniq(r.Permissions) {
			field(p)
		}
	}
	principals := append([]config.AdminPrincipal(nil), a.RBAC.Principals...)
	sort.Slice(principals, func(i, j int) bool { return principals[i].Name < principals[j].Name })
	for _, p := range principals {
		field("principal")
		field(p.Name)
		field(p.Role)
		field(strconv.FormatBool(p.Disabled))
		field(p.ExpiresAt.UTC().Format(time.RFC3339))
		field(strconv.FormatBool(strings.TrimSpace(p.Token) != ""))
	}
	return versionid.Process().Digest("admin-posture-generation", h.Sum(nil))
}

// wafBodyLimitStr renders a WAF request-body limit as a size string (e.g.
// "128k"), or "" when zero so the guided editor shows the default rather than a
// literal 0. It mirrors the global [waf] projection's encoding.
func wafBodyLimitStr(s config.Size) string {
	if s.Bytes() == 0 {
		return ""
	}
	if b, err := s.MarshalText(); err == nil {
		return string(b)
	}
	return ""
}

// effectiveWAFPolicy returns the WAF policy that applies to a location: its own
// [waf] override when present, otherwise the global [waf] policy. It returns nil
// when no policy applies.
func effectiveWAFPolicy(c *config.Config, loc *config.LocationConfig) *config.WAFConfig {
	if loc.WAF != nil {
		return loc.WAF
	}
	if c.WAF.Enabled {
		return &c.WAF
	}
	return nil
}

// wafModeOrDefault returns the configured WAF mode, defaulting to "block".
func wafModeOrDefault(mode string) string {
	if mode == "" {
		return "block"
	}
	return mode
}

// locationAuthState derives the guided-auth seed from a location's AuthConfig.
// Method reflects the dominant credential ("basic"/"jwt"/"forward"); a rule with
// only IP allow/deny lists is reported as "cidr". It carries no secret values.
func locationAuthState(a *config.AuthConfig) *LocationAuthState {
	s := &LocationAuthState{Allow: a.Allow, Deny: a.Deny}
	switch {
	case a.Basic != nil:
		s.Method = "basic"
		s.BasicFile = a.Basic.File
		s.BasicRealm = a.Basic.Realm
	case a.JWT != nil:
		s.Method = "jwt"
		s.JWTJWKSURL = a.JWT.JWKSURL
		s.JWTIssuer = a.JWT.Issuer
		s.JWTAudience = a.JWT.Audience
	case a.ForwardAuth != nil:
		s.Method = "forward"
		s.ForwardURL = a.ForwardAuth.URL
	default:
		s.Method = "cidr"
	}
	return s
}

// wafDist summarizes how the effective WAF policy is applied across all
// locations: how many are protected and, of those, how many enforce (block) vs.
// only detect, plus how many load the CRS. FirstMode is the enforcement mode of
// the first protected location seen.
type wafDist struct {
	Locations  int
	BlockLocs  int
	DetectLocs int
	CRSLocs    int
	FirstMode  string
}

// wafDistribution computes the per-location WAF coverage. Both projectSecurity
// (Security panel) and runtimeStatus (Overview status row) resolve WAF coverage
// through this single helper so the two surfaces never report a different mix.
func wafDistribution(c *config.Config) wafDist {
	var d wafDist
	for i := range c.Servers {
		srv := &c.Servers[i]
		for j := range srv.Locations {
			loc := &srv.Locations[j]
			w := effectiveWAFPolicy(c, loc)
			if w == nil || !w.Enabled {
				continue
			}
			d.Locations++
			mode := wafModeOrDefault(w.Mode)
			if d.FirstMode == "" {
				d.FirstMode = mode
			}
			if mode == "detect" {
				d.DetectLocs++
			} else {
				d.BlockLocs++
			}
			if w.CRSEnabled {
				d.CRSLocs++
			}
		}
	}
	return d
}

func projectTrafficControls(c *config.Config) TrafficControlsProjection {
	tcp := TrafficControlsProjection{
		QuotaPolicies:     projectQuotaPolicies(c),
		AdmissionPolicies: projectAdmissionPolicies(c),
	}
	if c.Compression.IsEnabled() {
		tcp.Compression = &CompressionProjection{}
		tcp.Compression.Enabled = true
		tcp.Compression.Encoders = c.Compression.Encoders
	}
	if c.RateLimit.Enabled {
		tcp.RateLimit = &RateLimitProjection{}
		tcp.RateLimit.Enabled = true
		tcp.RateLimit.Rate = c.RateLimit.Rate
		tcp.RateLimit.Burst = c.RateLimit.Burst
		tcp.RateLimit.Key = c.RateLimit.Key
	}
	if c.Cache.Enabled {
		tcp.Cache = &CacheProjection{}
		tcp.Cache.Enabled = true
		tcp.Cache.DefaultTTL = string(mustMarshal(c.Cache.DefaultTTL.MarshalText()))
		tcp.Cache.MemoryMax = string(mustMarshal(c.Cache.MemoryMaxSize.MarshalText()))
		tcp.Cache.DiskPath = c.Cache.DiskPath
	}
	al := c.Observability.AccessLog
	tcp.AccessLog = &AccessLogProjection{
		Enabled:     al.IsEnabled(),
		Sinks:       append([]string(nil), al.Sinks...),
		File:        al.File,
		Format:      al.Format,
		RotateMaxMB: al.RotateMaxMB,
		RotateKeep:  al.RotateKeep,
	}
	if c.Observability.Tracing.Enabled {
		t := c.Observability.Tracing
		tcp.Tracing = &TracingProjection{
			Enabled:     true,
			Exporter:    t.Exporter,
			Endpoint:    t.Endpoint,
			SampleRatio: t.SampleRatio,
			ServiceName: t.ServiceName,
			Insecure:    t.Insecure,
		}
	}
	return tcp
}

func projectQuotaPolicies(c *config.Config) []QuotaPolicyProjection {
	if c == nil || len(c.QuotaPolicies) == 0 {
		return []QuotaPolicyProjection{}
	}
	names := make([]string, 0, len(c.QuotaPolicies))
	for name := range c.QuotaPolicies {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]QuotaPolicyProjection, 0, len(names))
	for _, name := range names {
		policy := c.QuotaPolicies[name]
		projected := QuotaPolicyProjection{
			Name:       name,
			Mode:       policy.Mode,
			Rate:       policy.Rate,
			Burst:      policy.Burst,
			MaxCallers: policy.MaxCallers,
		}
		classNames := make([]string, 0, len(policy.Classes))
		for className := range policy.Classes {
			classNames = append(classNames, className)
		}
		sort.Strings(classNames)
		projected.Classes = make([]QuotaClassProjection, 0, len(classNames))
		for _, className := range classNames {
			class := policy.Classes[className]
			projected.Classes = append(projected.Classes, QuotaClassProjection{
				Name: className,
				Shared: QuotaLimitProjection{
					Rate:  class.Shared.Rate,
					Burst: class.Shared.Burst,
				},
				PerCaller: QuotaLimitProjection{
					Rate:  class.PerCaller.Rate,
					Burst: class.PerCaller.Burst,
				},
				PrincipalCount: len(class.Principals),
			})
		}
		poolNames := make([]string, 0, len(policy.Pools))
		for poolName := range policy.Pools {
			poolNames = append(poolNames, poolName)
		}
		sort.Strings(poolNames)
		projected.Pools = make([]QuotaPoolProjection, 0, len(poolNames))
		for _, poolName := range poolNames {
			pool := policy.Pools[poolName]
			projected.Pools = append(projected.Pools, QuotaPoolProjection{
				Name:  poolName,
				Class: pool.Class,
				CIDRs: append([]string(nil), pool.CIDRs...),
			})
		}
		operationNames := make([]string, 0, len(policy.Operations))
		for operationName := range policy.Operations {
			operationNames = append(operationNames, operationName)
		}
		sort.Strings(operationNames)
		projected.Operations = make([]QuotaOperationProjection, 0, len(operationNames))
		for _, operationName := range operationNames {
			operation := policy.Operations[operationName]
			projected.Operations = append(projected.Operations, QuotaOperationProjection{
				Name:                 operationName,
				MaxInFlight:          operation.MaxInFlight,
				MaxInFlightPerCaller: operation.MaxInFlightPerCaller,
				Shared: QuotaLimitProjection{
					Rate:  operation.Shared.Rate,
					Burst: operation.Shared.Burst,
				},
				PerCaller: QuotaLimitProjection{
					Rate:  operation.PerCaller.Rate,
					Burst: operation.PerCaller.Burst,
				},
			})
		}
		out = append(out, projected)
	}
	return out
}

func projectAdmissionPolicies(c *config.Config) []AdmissionPolicyProjection {
	if c == nil || len(c.AdmissionPolicies) == 0 {
		return []AdmissionPolicyProjection{}
	}
	names := make([]string, 0, len(c.AdmissionPolicies))
	for name := range c.AdmissionPolicies {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]AdmissionPolicyProjection, 0, len(names))
	for _, name := range names {
		policy := c.AdmissionPolicies[name]
		projected := AdmissionPolicyProjection{
			Name:       name,
			MaxCallers: policy.MaxCallers,
		}
		classNames := make([]string, 0, len(policy.Classes))
		for class := range policy.Classes {
			classNames = append(classNames, class)
		}
		sort.Strings(classNames)
		projected.Classes = make([]AdmissionClassProjection, 0, len(classNames))
		for _, className := range classNames {
			class := policy.Classes[className]
			item := AdmissionClassProjection{
				Name: className,
				Attempts: QuotaLimitProjection{
					Rate:  class.Attempts.Rate,
					Burst: class.Attempts.Burst,
				},
				MaxActive:          class.MaxActive,
				MaxActivePerCaller: class.MaxActivePerCaller,
			}
			if class.PerCallerAttempts != nil {
				item.PerCallerAttempts = &QuotaLimitProjection{
					Rate:  class.PerCallerAttempts.Rate,
					Burst: class.PerCallerAttempts.Burst,
				}
			}
			projected.Classes = append(projected.Classes, item)
		}
		certificates := append([]config.AdmissionCertificateMatch(nil), policy.Certificates...)
		sort.Slice(certificates, func(i, j int) bool {
			if certificates[i].SHA256 != certificates[j].SHA256 {
				return certificates[i].SHA256 < certificates[j].SHA256
			}
			return certificates[i].Class < certificates[j].Class
		})
		projected.Certificates = make([]AdmissionCertificateProjection, 0, len(certificates))
		for _, certificate := range certificates {
			projected.Certificates = append(projected.Certificates, AdmissionCertificateProjection{
				SHA256: certificate.SHA256,
				Class:  certificate.Class,
			})
		}
		out = append(out, projected)
	}
	return out
}

func mustMarshal(b []byte, _ error) []byte { return b }
func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// TranscodeProjection exposes the fields of a grpc_transcode location so the
// console can offer quick edits for target/descriptor/options and seed the
// full designer when the operator chooses deep editing.
type TranscodeProjection struct {
	DescriptorSet      string `json:"descriptor_set"`
	UseReflection      bool   `json:"use_reflection"`
	TLS                bool   `json:"tls"`
	PreserveProtoNames bool   `json:"preserve_proto_field_names"`
	Streaming          bool   `json:"streaming"`
	StreamMode         string `json:"stream_mode,omitempty"`
	MaxMessageSize     string `json:"max_message_size,omitempty"`
}

// BackendStateAvailable mirrors upstream.StateAvailable and is the one backend
// state this package has to reason about rather than merely pass through.
//
// This package receives backend state as a plain string through a hook rather
// than importing the runtime, so the two can drift silently. It is exported so
// internal/app, which imports both packages, can pin it to the enum; the value
// is already part of the wire contract, so exporting it widens nothing.
const BackendStateAvailable = "available"

// poolVerdict rolls a pool's backends up to one word.
//
// It is served rather than computed in the browser so the Console and the API
// cannot disagree during an incident (ADR 0014). "unknown" is distinct from
// "down": a pool with no live state has not been observed, which is not the
// same as having been observed to be failing.
func poolVerdict(backends []BackendProjection, servingGroup string) string {
	// A live "none" is an observed absence of a serving tier.
	if servingGroup == "none" {
		return "down"
	}
	if len(backends) == 0 {
		return "unknown"
	}
	known, available, unavailable := 0, 0, 0
	for _, b := range backends {
		if b.State == "" {
			continue
		}
		// Readiness of an idle tier is not ordinary serving capacity.
		inServingTier := (servingGroup != "primary" || !b.Backup) && (servingGroup != "standby" || b.Backup)
		if inServingTier {
			known++
		}
		if b.State != BackendStateAvailable {
			unavailable++
		} else if inServingTier {
			available++
		}
	}
	switch {
	case known == 0:
		return "unknown"
	case available == 0:
		return "down"
	case unavailable > 0 || servingGroup == "standby":
		return "degraded"
	default:
		return "healthy"
	}
}

// durationOverride renders a route override, or "" when it inherits.
func durationOverride(d config.Duration) string {
	if d == 0 {
		return ""
	}
	return d.Std().String()
}
