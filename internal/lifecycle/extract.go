// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package lifecycle

import (
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"jul/internal/config"
)

// extractors maps every registry path to a function returning its effective
// value in a comparison-stable form. The map is built from the registry itself,
// so a new entry gets a schema-derived extractor automatically and a path only
// has to declare a special extractor when it needs different comparison
// semantics.
var extractors map[string]func(*config.Config) any

func init() {
	extractors = make(map[string]func(*config.Config) any, len(Registry))
	for _, e := range Registry {
		path := e.Path
		fn, ok := specialExtractor(path)
		if !ok {
			fn = func(cfg *config.Config) any { return extractGeneric(cfg, path) }
		}
		if e.Secret {
			inner := fn
			fn = func(cfg *config.Config) any { return digestValues(inner(cfg)) }
		}
		extractors[path] = fn
	}
}

// EffectiveValue returns the comparison-stable effective value of a registry
// path from an already-resolved configuration. Secret-bearing paths yield
// digests, never the configured value, so the result is safe to compare and to
// store in a fingerprint.
//
// The second result is false when the path has no disposition.
func EffectiveValue(cfg *config.Config, path string) (any, bool) {
	fn, ok := extractors[path]
	if !ok {
		return nil, false
	}
	return fn(cfg), true
}

// extractGeneric navigates the resolved configuration along a dotted registry
// path using the TOML-tagged schema. A wildcard segment expands the matching
// slice or map into a map keyed by the element's operational identity, or by
// declaration index where order affects runtime behavior.
func extractGeneric(cfg *config.Config, path string) any {
	return walkPath(reflect.ValueOf(cfg), strings.Split(path, "."))
}

func walkPath(v reflect.Value, parts []string) any {
	if len(parts) == 0 {
		return normalizeValue(v)
	}

	part := parts[0]
	rest := parts[1:]

	if part == "*" {
		v = deref(v)
		if !v.IsValid() {
			return nil
		}
		switch v.Kind() {
		case reflect.Slice, reflect.Array:
			out := make(map[string]any, v.Len())
			serverOrdinals := make(map[string]int)
			for i := 0; i < v.Len(); i++ {
				elem := v.Index(i)
				key := collectionKey(elem, i)
				if elem.Type() == reflect.TypeOf(config.ServerConfig{}) {
					listen := elem.FieldByName("Listen").String()
					key = serverOrdinalKey(listen, serverOrdinals[listen])
					serverOrdinals[listen]++
				}
				out[key] = walkPath(elem, rest)
			}
			return out
		case reflect.Map:
			out := make(map[string]any, v.Len())
			for _, k := range v.MapKeys() {
				out[fmt.Sprint(k.Interface())] = walkPath(v.MapIndex(k), rest)
			}
			return out
		}
		return nil
	}

	v = deref(v)
	if v.Kind() != reflect.Struct {
		return nil
	}
	f := fieldByTOML(v, part)
	if !f.IsValid() {
		return nil
	}
	return walkPath(f, rest)
}

// normalizeValue converts a reflect.Value into a deep-equal-stable form:
// strings, ints, floats, bools, []any and map[string]any.
func normalizeValue(v reflect.Value) any {
	v = deref(v)
	if !v.IsValid() {
		return nil
	}
	if v.Type() == timeType {
		return v.Interface().(time.Time).UTC().Format(time.RFC3339Nano)
	}

	switch v.Kind() {
	case reflect.String:
		return v.String()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return int(v.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return int(v.Uint())
	case reflect.Float32, reflect.Float64:
		return v.Float()
	case reflect.Bool:
		return v.Bool()
	case reflect.Slice, reflect.Array:
		out := make([]any, v.Len())
		for i := 0; i < v.Len(); i++ {
			out[i] = normalizeValue(v.Index(i))
		}
		return out
	case reflect.Map:
		out := make(map[string]any, v.Len())
		for _, k := range v.MapKeys() {
			out[fmt.Sprint(k.Interface())] = normalizeValue(v.MapIndex(k))
		}
		return out
	case reflect.Struct:
		out := make(map[string]any)
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			tag := f.Tag.Get("toml")
			if tag == "" || tag == "-" {
				continue
			}
			out[strings.Split(tag, ",")[0]] = normalizeValue(v.Field(i))
		}
		return out
	default:
		return fmt.Sprint(v.Interface())
	}
}

var timeType = reflect.TypeOf(time.Time{})

// deref follows pointers, returning an invalid value when a nil pointer is hit
// so an omitted optional block stays distinguishable from an empty one.
func deref(v reflect.Value) reflect.Value {
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return reflect.Value{}
		}
		v = v.Elem()
	}
	return v
}

func fieldByTOML(v reflect.Value, name string) reflect.Value {
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("toml")
		if tag == "" || tag == "-" {
			continue
		}
		if strings.Split(tag, ",")[0] == name {
			return v.Field(i)
		}
	}
	return reflect.Value{}
}

// collectionKey returns the identity of a collection element. Collections whose
// order carries no runtime meaning are keyed by the identity the operational
// code addresses them with, so reordering the document produces no diff.
// Collections where order is part of the behavior are keyed by index.
func collectionKey(elem reflect.Value, index int) string {
	elem = deref(elem)
	if !elem.IsValid() {
		return strconv.Itoa(index)
	}

	switch elem.Type() {
	case reflect.TypeOf(config.UpstreamConfig{}), reflect.TypeOf(config.AdminPrincipal{}), reflect.TypeOf(config.AdminRole{}):
		return elem.FieldByName("Name").String()
	case reflect.TypeOf(config.StreamServer{}):
		return streamKey(elem.Addr().Interface().(*config.StreamServer))
	default:
		return strconv.Itoa(index)
	}
}

func serverOrdinalKey(listen string, ordinal int) string {
	return strconv.Itoa(ordinal) + "@" + listen
}

// streamKey is the operational identity of an L4 listener, matching the
// "proto|addr" key the stream server binds with.
func streamKey(s *config.StreamServer) string {
	return normalizeStreamProtocol(s.Protocol) + "|" + strings.TrimSpace(s.Listen)
}

// sniKey is the order-insensitive rendering of a server block's host names.
func sniKey(names []string) string {
	if len(names) == 0 {
		return "_default_"
	}
	return strings.Join(sortedCopy(names), ",")
}

func sortedCopy(xs []string) []string {
	cp := append([]string(nil), xs...)
	sort.Strings(cp)
	return cp
}

func perLocationResilience(fn func(*config.LocationResilienceConfig) any) func(*config.Config) any {
	zero := &config.LocationResilienceConfig{}
	return func(cfg *config.Config) any {
		return perServer(cfg, func(s *config.ServerConfig) any {
			locs := make(map[string]any, len(s.Locations))
			for j := range s.Locations {
				r := s.Locations[j].Resilience
				if r == nil {
					r = zero
				}
				locs[strconv.Itoa(j)] = fn(r)
			}
			return locs
		})
	}
}

// digestValues replaces every string in a normalized value with its digest so a
// secret-bearing path can be compared without the value leaving the process.
func digestValues(v any) any {
	switch t := v.(type) {
	case string:
		return digestString(t)
	case []any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = digestValues(t[i])
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, vv := range t {
			out[k] = digestValues(vv)
		}
		return out
	default:
		return v
	}
}

// perListener groups a per-server-block value by listen address and then by the
// block's host-name set, mirroring how the runtime binds one TLS/HTTP-3 listener
// per address and selects certificates by SNI. Address keying lets
// DiffAddressAware ignore addresses that were added or removed rather than
// edited.
func perListener(cfg *config.Config, fn func(*config.ServerConfig) any) any {
	type dnsListenerValue struct {
		names map[string]bool
		value any
	}
	byAddr := map[string]any{}
	dnsValues := map[string]map[string]*dnsListenerValue{}
	for i := range cfg.Servers {
		s := &cfg.Servers[i]
		hosts, ok := byAddr[s.Listen].(map[string]any)
		if !ok {
			hosts = map[string]any{}
			byAddr[s.Listen] = hosts
		}
		key := sniKey(s.ServerNames)
		value := fn(s)
		if isDNSACMEServer(s) {
			values := dnsValues[s.Listen]
			if values == nil {
				values = map[string]*dnsListenerValue{}
				dnsValues[s.Listen] = values
			}
			valueKey := digestString(fmt.Sprintf("%#v", value))
			group := values[valueKey]
			if group == nil {
				group = &dnsListenerValue{names: map[string]bool{}, value: value}
				values[valueKey] = group
			}
			for _, name := range strings.Split(dnsCertificateKey(s), "\x00") {
				group.names[name] = true
			}
			continue
		}
		hosts[key] = value
	}
	for addr, values := range dnsValues {
		hosts := byAddr[addr].(map[string]any)
		for valueKey, group := range values {
			names := make([]string, 0, len(group.names))
			for name := range group.names {
				names = append(names, name)
			}
			sort.Strings(names)
			key := "dns:" + digestString(strings.Join(names, "\x00")) + ":" + valueKey
			hosts[key] = group.value
		}
	}
	return byAddr
}

func isDNSACMEServer(s *config.ServerConfig) bool {
	return s.TLS != nil && s.TLS.Enabled && s.TLS.ACME != nil && s.TLS.ACME.Enabled && s.TLS.ACME.Challenge == "dns-01"
}

func dnsCertificateKey(s *config.ServerConfig) string {
	names := s.TLS.ACME.Domains
	if len(names) == 0 {
		names = s.ServerNames
	}
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")] = true
	}
	canonical := make([]string, 0, len(set))
	for name := range set {
		canonical = append(canonical, name)
	}
	sort.Strings(canonical)
	return strings.Join(canonical, "\x00")
}

func dnsManagerValue(fn func(*config.ACMEConfig) any) func(*config.Config) any {
	return func(cfg *config.Config) any {
		type listenerGroup struct {
			names map[string]bool
			acme  *config.ACMEConfig
		}
		listeners := map[string]*listenerGroup{}
		for i := range cfg.Servers {
			s := &cfg.Servers[i]
			if !isDNSACMEServer(s) {
				continue
			}
			group := listeners[s.Listen]
			if group == nil {
				group = &listenerGroup{names: map[string]bool{}, acme: s.TLS.ACME}
				listeners[s.Listen] = group
			}
			for _, name := range strings.Split(dnsCertificateKey(s), "\x00") {
				group.names[name] = true
			}
		}
		groups := map[string]any{}
		for _, listener := range listeners {
			names := make([]string, 0, len(listener.names))
			for name := range listener.names {
				names = append(names, name)
			}
			sort.Strings(names)
			groups[digestString(strings.Join(names, "\x00"))] = fn(listener.acme)
		}
		return groups
	}
}

// locationBackendTLS groups a location's backend_tls field by listen address,
// then by server and location declaration indices. The address keying
// is what lets DiffAddressAware ignore listeners the reload added or removed
// rather than reporting them as a restart for an untouched address.
func locationBackendTLS(fn func(*config.BackendTLSConfig) any) func(*config.Config) any {
	return func(cfg *config.Config) any {
		byAddr := make(map[string]any)
		ordinals := make(map[string]int)
		for i := range cfg.Servers {
			s := &cfg.Servers[i]
			servers, ok := byAddr[s.Listen].(map[string]any)
			if !ok {
				servers = make(map[string]any)
				byAddr[s.Listen] = servers
			}
			locations := make(map[string]any, len(s.Locations))
			for i := range s.Locations {
				loc := &s.Locations[i]
				if loc.BackendTLS == nil {
					continue
				}
				locations[strconv.Itoa(i)] = fn(loc.BackendTLS)
			}
			servers[strconv.Itoa(ordinals[s.Listen])] = locations
			ordinals[s.Listen]++
		}
		return byAddr
	}
}

// perServer preserves order between blocks sharing a listener.
func perServer(cfg *config.Config, fn func(*config.ServerConfig) any) any {
	out := make(map[string]any, len(cfg.Servers))
	ordinals := make(map[string]int)
	for i := range cfg.Servers {
		s := &cfg.Servers[i]
		out[serverOrdinalKey(s.Listen, ordinals[s.Listen])] = fn(s)
		ordinals[s.Listen]++
	}
	return out
}

func tlsValue(fn func(*config.TLSConfig) any) func(*config.Config) any {
	return func(cfg *config.Config) any {
		return perListener(cfg, func(s *config.ServerConfig) any {
			if s.TLS == nil {
				return nil
			}
			return fn(s.TLS)
		})
	}
}

func clientAuthValue(fn func(*config.ClientAuthConfig) any) func(*config.Config) any {
	return tlsValue(func(t *config.TLSConfig) any {
		if t.ClientAuth == nil {
			return nil
		}
		return fn(t.ClientAuth)
	})
}

func acmeValue(fn func(*config.ACMEConfig) any) func(*config.Config) any {
	return tlsValue(func(t *config.TLSConfig) any {
		if t.ACME == nil {
			return nil
		}
		return fn(t.ACME)
	})
}

func rfc2136Value(fn func(*config.RFC2136Config) any) func(*config.Config) any {
	return dnsManagerValue(func(a *config.ACMEConfig) any {
		if a.RFC2136 == nil {
			return nil
		}
		return fn(a.RFC2136)
	})
}

// adminTLSValue is the admin.tls analogue of tlsValue (#336): there is exactly
// one admin listener, not one per server block, so no perListener grouping is
// needed.
func adminTLSValue(fn func(*config.AdminTLSConfig) any) func(*config.Config) any {
	return func(cfg *config.Config) any {
		if cfg.Admin.TLS == nil {
			return nil
		}
		return fn(cfg.Admin.TLS)
	}
}

// adminClientAuthValue is the admin.tls.client_auth analogue of
// clientAuthValue (#336): nil-safe access to the one admin listener's
// client_auth block, matching adminTLSValue's no-perListener-grouping shape.
func adminClientAuthValue(fn func(*config.ClientAuthConfig) any) func(*config.Config) any {
	return adminTLSValue(func(t *config.AdminTLSConfig) any {
		if t.ClientAuth == nil {
			return nil
		}
		return fn(t.ClientAuth)
	})
}

// specialExtractor returns the extractor for paths whose comparison shape is not
// the plain schema walk: listener-scoped values, file-content digests, pointer
// defaults resolved to their effective value, and lists whose order carries no
// runtime meaning.
func specialExtractor(path string) (func(*config.Config) any, bool) {
	switch path {
	case "download_pacing.enabled":
		return func(c *config.Config) any {
			return c.DownloadPacing != nil && c.DownloadPacing.Enabled
		}, true
	case "upload_pacing.enabled":
		return func(c *config.Config) any {
			return c.UploadPacing != nil && c.UploadPacing.Enabled
		}, true
	case "upload_pacing.admission_timeout":
		return func(c *config.Config) any { return c.UploadPacing.EffectiveAdmissionTimeout() }, true
	case "upload_pacing.read_stall_timeout":
		return func(c *config.Config) any { return c.UploadPacing.EffectiveReadStallTimeout() }, true
	case "upload_pacing.max_upload_duration":
		return func(c *config.Config) any { return c.UploadPacing.EffectiveMaxUploadDuration() }, true

	// ── Listener-bound TLS material ────────────────────────────────────────
	case "servers.*.tls.enabled":
		return tlsValue(func(t *config.TLSConfig) any { return t.Enabled }), true
	case "servers.*.tls.min_version":
		return tlsValue(func(t *config.TLSConfig) any { return t.MinVersion }), true
	case "servers.*.tls.cert":
		return tlsValue(func(t *config.TLSConfig) any { return digestTLSMaterial(t.Cert) }), true
	case "servers.*.tls.key":
		return tlsValue(func(t *config.TLSConfig) any { return digestTLSMaterial(t.Key) }), true
	case "servers.*.tls.client_auth.mode":
		return clientAuthValue(func(c *config.ClientAuthConfig) any { return c.Mode }), true
	case "servers.*.tls.client_auth.ca_file":
		return clientAuthValue(func(c *config.ClientAuthConfig) any { return digestTLSMaterial(c.CAFile) }), true
	case "servers.*.tls.client_auth.crl_file":
		return clientAuthValue(func(c *config.ClientAuthConfig) any { return digestTLSMaterial(c.CRLFile) }), true
	case "servers.*.tls.client_auth.verify_san":
		return clientAuthValue(func(c *config.ClientAuthConfig) any { return sortedCopy(c.VerifySAN) }), true

	// ── Admin listener TLS (#336) ───────────────────────────────────────────
	case "admin.tls.enabled":
		return adminTLSValue(func(t *config.AdminTLSConfig) any { return t.Enabled }), true
	case "admin.tls.min_version":
		return adminTLSValue(func(t *config.AdminTLSConfig) any { return t.MinVersion }), true
	case "admin.tls.cert":
		return adminTLSValue(func(t *config.AdminTLSConfig) any { return digestTLSMaterial(t.Cert) }), true
	case "admin.tls.key":
		return adminTLSValue(func(t *config.AdminTLSConfig) any { return digestTLSMaterial(t.Key) }), true
	case "admin.tls.client_auth.mode":
		return adminClientAuthValue(func(c *config.ClientAuthConfig) any { return c.Mode }), true
	case "admin.tls.client_auth.ca_file":
		return adminClientAuthValue(func(c *config.ClientAuthConfig) any { return digestTLSMaterial(c.CAFile) }), true
	case "admin.tls.client_auth.crl_file":
		return adminClientAuthValue(func(c *config.ClientAuthConfig) any { return digestTLSMaterial(c.CRLFile) }), true
	case "admin.tls.client_auth.verify_san":
		return adminClientAuthValue(func(c *config.ClientAuthConfig) any { return sortedCopy(c.VerifySAN) }), true
	case "admin.tls.client_auth.forward_certificate":
		// Validation rejects a non-none value: the admin API has no backend to
		// forward a client certificate to. The extractor reports only whether
		// one is configured at all, mirroring servers.*.tls.acme.dns_provider,
		// so a never-consumable field still resolves to a stable value.
		return adminClientAuthValue(func(c *config.ClientAuthConfig) any {
			v := strings.ToLower(strings.TrimSpace(c.ForwardCertificate))
			return v != "" && v != "none"
		}), true

	// ── ACME ───────────────────────────────────────────────────────────────
	case "servers.*.tls.acme.enabled":
		return acmeValue(func(a *config.ACMEConfig) any { return a.Enabled }), true
	case "servers.*.tls.acme.email":
		return acmeValue(func(a *config.ACMEConfig) any { return a.Email }), true
	case "servers.*.tls.acme.ca":
		return acmeValue(func(a *config.ACMEConfig) any { return a.CA }), true
	case "servers.*.tls.acme.domains":
		return func(cfg *config.Config) any {
			return perListener(cfg, func(s *config.ServerConfig) any {
				if isDNSACMEServer(s) {
					return true
				}
				if s.TLS == nil || s.TLS.ACME == nil {
					return nil
				}
				return sortedCopy(s.TLS.ACME.Domains)
			})
		}, true
	case "servers.*.tls.acme.challenge":
		return acmeValue(func(a *config.ACMEConfig) any { return a.Challenge }), true
	case "servers.*.tls.acme.cache_dir":
		return acmeValue(func(a *config.ACMEConfig) any { return a.CacheDir }), true
	case "servers.*.tls.acme.ocsp_stapling":
		return acmeValue(func(a *config.ACMEConfig) any { return a.OCSPStaplingEnabled() }), true
	case "servers.*.tls.acme.dns_provider":
		return dnsManagerValue(func(a *config.ACMEConfig) any {
			return map[string]any{
				"provider": a.DNSProvider, "ca": a.CA, "email": a.Email,
				"challenge": a.Challenge, "cache_dir": a.CacheDir,
			}
		}), true
	case "servers.*.tls.acme.rfc2136.server":
		return rfc2136Value(func(d *config.RFC2136Config) any { return d.Server }), true
	case "servers.*.tls.acme.rfc2136.observers":
		return rfc2136Value(func(d *config.RFC2136Config) any { return d.Observers }), true
	case "servers.*.tls.acme.rfc2136.cname_delegations.*.target",
		"servers.*.tls.acme.rfc2136.cname_delegations.*.observers":
		return rfc2136Value(func(d *config.RFC2136Config) any { return d.CNAMEDelegations }), true
	case "servers.*.tls.acme.rfc2136.zone":
		return rfc2136Value(func(d *config.RFC2136Config) any { return d.Zone }), true
	case "servers.*.tls.acme.rfc2136.tsig_key_name":
		return rfc2136Value(func(d *config.RFC2136Config) any { return d.TSIGKeyName }), true
	case "servers.*.tls.acme.rfc2136.tsig_secret":
		return rfc2136Value(func(d *config.RFC2136Config) any { return d.TSIGSecret }), true
	case "servers.*.tls.acme.rfc2136.propagation_timeout":
		return rfc2136Value(func(d *config.RFC2136Config) any { return d.PropagationTimeout }), true
	case "servers.*.tls.acme.rfc2136.poll_interval":
		return rfc2136Value(func(d *config.RFC2136Config) any { return d.PollInterval }), true
	case "servers.*.locations.*.rate_limit.max_conns":
		// Validation rejects a location-scoped connection cap. Presence is the
		// only signal preview needs, and it stays stable when locations are added.
		return func(cfg *config.Config) any {
			for i := range cfg.Servers {
				for j := range cfg.Servers[i].Locations {
					if rl := cfg.Servers[i].Locations[j].RateLimit; rl != nil && rl.MaxConns != 0 {
						return true
					}
				}
			}
			return false
		}, true

	// ── Other listener-bound settings ──────────────────────────────────────
	case "servers.*.h2c":
		return func(cfg *config.Config) any {
			return perListener(cfg, func(s *config.ServerConfig) any { return s.H2C })
		}, true
	case "stream.*.protocol":
		// An omitted protocol means "tcp"; comparing the raw value would report
		// a spurious change when a document spells the default out.
		return func(cfg *config.Config) any {
			out := make(map[string]any, len(cfg.Streams))
			for i := range cfg.Streams {
				s := &cfg.Streams[i]
				out[streamKey(s)] = normalizeStreamProtocol(s.Protocol)
			}
			return out
		}, true
	case "servers.*.http3.enabled":
		return func(cfg *config.Config) any {
			return perListener(cfg, func(s *config.ServerConfig) any { return s.HTTP3 != nil && s.HTTP3.Enabled })
		}, true
	case "servers.*.http3.alt_svc_max_age":
		return func(cfg *config.Config) any {
			return perListener(cfg, func(s *config.ServerConfig) any {
				if s.HTTP3 == nil {
					return 0
				}
				return s.HTTP3.AltSvcMaxAge
			})
		}, true

	// ── Effective values behind optional pointers ──────────────────────────
	case "global.worker_threads":
		return func(cfg *config.Config) any { return effectiveWorkerThreads(cfg.Global.WorkerThreads) }, true
	case "observability.access_log.enabled":
		return func(cfg *config.Config) any { return cfg.Observability.AccessLog.IsEnabled() }, true
	case "compression.enabled":
		return func(cfg *config.Config) any { return cfg.Compression.IsEnabled() }, true
	case "admin.console":
		return func(cfg *config.Config) any { return cfg.Admin.ConsoleEnabled() }, true
	case "cache.strip_tag_headers":
		return func(cfg *config.Config) any { return cfg.Cache.StripTagHeadersEnabled() }, true
	case "cache.reload_policy":
		return func(cfg *config.Config) any {
			if strings.EqualFold(strings.TrimSpace(cfg.Cache.ReloadPolicy), "invalidate") {
				return "invalidate"
			}
			return "retain"
		}, true
	case "cache.tag_headers":
		return func(cfg *config.Config) any {
			if len(cfg.Cache.TagHeaders) == 0 {
				return []string(nil)
			}
			out := make([]string, len(cfg.Cache.TagHeaders))
			for i, h := range cfg.Cache.TagHeaders {
				out[i] = strings.ToLower(strings.TrimSpace(h))
			}
			sort.Strings(out)
			return out
		}, true

	// ── Order-insensitive lists ────────────────────────────────────────────
	case "upstreams.*.resilience.retry_on":
		return func(cfg *config.Config) any {
			out := make(map[string]any, len(cfg.Upstreams))
			for i := range cfg.Upstreams {
				up := &cfg.Upstreams[i]
				if up.Resilience == nil || len(up.Resilience.RetryOn) == 0 {
					out[up.Name] = []string(nil)
					continue
				}
				out[up.Name] = sortedCopy(up.Resilience.RetryOn)
			}
			return out
		}, true
	case "upstreams.*.resilience.circuit_on":
		return func(cfg *config.Config) any {
			out := make(map[string]any, len(cfg.Upstreams))
			for i := range cfg.Upstreams {
				up := &cfg.Upstreams[i]
				if up.Resilience == nil || len(up.Resilience.CircuitOn) == 0 {
					out[up.Name] = []string(nil)
					continue
				}
				out[up.Name] = sortedCopy(up.Resilience.CircuitOn)
			}
			return out
		}, true
	case "servers.*.locations.*.resilience.max_connections_per_backend":
		return perLocationResilience(func(r *config.LocationResilienceConfig) any { return r.MaxConnectionsPerBackend }), true
	case "servers.*.locations.*.resilience.retry_attempts":
		return perLocationResilience(func(r *config.LocationResilienceConfig) any { return r.RetryAttempts }), true
	case "servers.*.locations.*.resilience.retry_deadline":
		return perLocationResilience(func(r *config.LocationResilienceConfig) any { return int(r.RetryDeadline) }), true
	case "servers.*.locations.*.resilience.retry_backoff_initial":
		return perLocationResilience(func(r *config.LocationResilienceConfig) any { return int(r.RetryBackoffInitial) }), true
	case "servers.*.locations.*.resilience.retry_backoff_max":
		return perLocationResilience(func(r *config.LocationResilienceConfig) any { return int(r.RetryBackoffMax) }), true
	case "servers.*.locations.*.resilience.retry_on":
		return func(cfg *config.Config) any {
			return perServer(cfg, func(s *config.ServerConfig) any {
				locs := make(map[string]any, len(s.Locations))
				for j := range s.Locations {
					l := &s.Locations[j]
					if l.Resilience == nil || l.Resilience.RetryOn == nil {
						locs[strconv.Itoa(j)] = nil
						continue
					}
					if len(*l.Resilience.RetryOn) == 0 {
						locs[strconv.Itoa(j)] = []string{}
						continue
					}
					locs[strconv.Itoa(j)] = sortedCopy(*l.Resilience.RetryOn)
				}
				return locs
			})
		}, true
	case "observability.access_log.sinks":
		return func(cfg *config.Config) any { return sortedCopy(cfg.Observability.AccessLog.Sinks) }, true
	case "egress.allow":
		return func(cfg *config.Config) any { return sortedCopy(cfg.Egress.Allow) }, true
	case "compression.types":
		return func(cfg *config.Config) any { return sortedCopy(cfg.Compression.Types) }, true
	case "servers.*.server_names":
		return func(cfg *config.Config) any {
			return perServer(cfg, func(s *config.ServerConfig) any { return sortedCopy(s.ServerNames) })
		}, true
	case "servers.*.plugins":
		return func(cfg *config.Config) any {
			return perServer(cfg, func(s *config.ServerConfig) any { return append([]string(nil), s.Plugins...) })
		}, true
	case "servers.*.locations.*.backend_tls.ca_file":
		return locationBackendTLS(func(b *config.BackendTLSConfig) any { return digestTLSMaterial(b.CAFile) }), true
	case "servers.*.locations.*.backend_tls.ca_mode":
		return locationBackendTLS(func(b *config.BackendTLSConfig) any { return b.CAMode }), true
	case "servers.*.locations.*.backend_tls.client_cert":
		return locationBackendTLS(func(b *config.BackendTLSConfig) any { return digestTLSMaterial(b.ClientCert) }), true
	case "servers.*.locations.*.backend_tls.client_key":
		return locationBackendTLS(func(b *config.BackendTLSConfig) any { return digestTLSMaterial(b.ClientKey) }), true
	case "servers.*.locations.*.backend_tls.insecure_skip_verify":
		return locationBackendTLS(func(b *config.BackendTLSConfig) any { return b.InsecureSkipVerify }), true
	case "servers.*.locations.*.backend_tls.min_version":
		return locationBackendTLS(func(b *config.BackendTLSConfig) any { return b.MinVersion }), true
	case "servers.*.locations.*.backend_tls.peer_identities":
		return locationBackendTLS(func(b *config.BackendTLSConfig) any { return sortedCopy(b.PeerIdentities) }), true
	case "servers.*.locations.*.backend_tls.server_name":
		return locationBackendTLS(func(b *config.BackendTLSConfig) any { return b.ServerName }), true
	case "servers.*.locations.*.plugins":
		return func(cfg *config.Config) any {
			return perServer(cfg, func(s *config.ServerConfig) any {
				locs := make(map[string]any, len(s.Locations))
				for j := range s.Locations {
					l := &s.Locations[j]
					locs[strconv.Itoa(j)] = append([]string(nil), l.Plugins...)
				}
				return locs
			})
		}, true
	case "servers.*.locations.*.cache_policy.bypass_cookies":
		return func(cfg *config.Config) any {
			return perServer(cfg, func(s *config.ServerConfig) any {
				locs := make(map[string]any, len(s.Locations))
				for j := range s.Locations {
					l := &s.Locations[j]
					if l.CachePolicy == nil || len(l.CachePolicy.BypassCookies) == 0 {
						locs[strconv.Itoa(j)] = []string(nil)
						continue
					}
					out := make([]string, len(l.CachePolicy.BypassCookies))
					for k, c := range l.CachePolicy.BypassCookies {
						out[k] = strings.ToLower(strings.TrimSpace(c))
					}
					sort.Strings(out)
					locs[strconv.Itoa(j)] = out
				}
				return locs
			})
		}, true
	}
	return nil, false
}
