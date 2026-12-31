// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

// This file holds the per-location and location-referenced validators (actions,
// gRPC transcoding, plugins, proxy_pass, and match), split out of validate.go to
// keep each validation file focused and under the size bar (Finding CQ-3).

// validateLocation checks a single location for a valid, unambiguous action and
// that any referenced resources are well-formed.
func validateLocation(loc LocationConfig, where string, upstreamNames map[string]int, plugins map[string]PluginConfig, checkFiles bool) []error {
	var errs []error
	errs = append(errs, validateLocationValues(loc, where)...)
	errs = append(errs, validateMIME(loc.MIME, where)...)
	if loc.Expires != nil {
		if loc.Expires.Std()%time.Second != 0 {
			errs = append(errs, fmt.Errorf("%s.expires: must be a whole number of seconds", where))
		}
		if loc.CacheControl != "" {
			errs = append(errs, fmt.Errorf("%s: expires and cache_control conflict; use response_headers for an ordered override", where))
		}
	}

	if loc.ProxyBuffering != nil && (*loc.ProxyBuffering || loc.ProxyPass == "") {
		errs = append(errs, fmt.Errorf("%s.proxy_buffering: only false on a proxy location is supported", where))
	}

	// Count configured actions to catch conflicts (e.g. root + proxy_pass).
	var actions []string
	if loc.Root != "" {
		actions = append(actions, "root")
	}
	if loc.ProxyPass != "" {
		actions = append(actions, "proxy_pass")
	}
	if loc.FastCGIPass != "" {
		actions = append(actions, "fastcgi_pass")
		errs = append(errs, validateCGIPass("fastcgi_pass", loc.FastCGIPass, where, upstreamNames)...)
	}
	if loc.UWSGIPass != "" {
		actions = append(actions, "uwsgi_pass")
		errs = append(errs, validateCGIPass("uwsgi_pass", loc.UWSGIPass, where, upstreamNames)...)
	}
	// redirect and return combine into a single redirect action: when both are
	// set, return is the redirect's status code (see router.redirectHandler), so
	// they are not in conflict. A bare return (no target) is its own action.
	switch {
	case loc.Redirect != "" && loc.Return != 0:
		actions = append(actions, "redirect")
		if loc.Return < 300 || loc.Return > 399 {
			errs = append(errs, fmt.Errorf("%s: return %d cannot be combined with a redirect target (use a 3xx status)", where, loc.Return))
		}
	case loc.Redirect != "":
		actions = append(actions, "redirect")
	case loc.Return != 0:
		actions = append(actions, "return")
	}
	if loc.Deny {
		actions = append(actions, "deny")
	}
	if loc.GRPCTranscode != nil {
		actions = append(actions, "grpc_transcode")
	}
	if loc.Plugin != "" {
		actions = append(actions, "plugin")
	}
	if len(actions) > 1 {
		errs = append(errs, fmt.Errorf("%s: conflicting actions %v (set exactly one)", where, actions))
	}

	if loc.ProxyPass != "" {
		errs = append(errs, validateProxyPass(loc.ProxyPass, where, upstreamNames)...)
	}
	// gRPC passthrough (grpc = true) is a flavor of proxy_pass, not a standalone
	// action; it requires proxy_pass to name the gRPC backend. Whether the build
	// can serve it (the "grpc" tag) is reported at handler build time.
	if loc.GRPC && loc.ProxyPass == "" {
		errs = append(errs, fmt.Errorf("%s: grpc = true requires proxy_pass (the gRPC backend)", where))
	}

	if loc.GRPCTranscode != nil {
		errs = append(errs, validateGRPCTranscode(loc.GRPCTranscode, where+".grpc_transcode", upstreamNames, checkFiles)...)
	}

	// Handler plugin action must reference a "handler" plugin; per-location
	// middleware plugins must reference "middleware" plugins.
	if loc.Plugin != "" {
		errs = append(errs, validatePluginRef(plugins, loc.Plugin, "handler", where+".plugin")...)
	}
	for k, name := range loc.Plugins {
		errs = append(errs, validatePluginRef(plugins, name, "middleware", fmt.Sprintf("%s.plugins[%d]", where, k))...)
	}

	for k, rw := range loc.Rewrites {
		if _, err := regexp.Compile(rw.Pattern); err != nil {
			errs = append(errs, fmt.Errorf("%s.rewrites[%d]: invalid pattern %q: %v", where, k, rw.Pattern, err))
		}
		switch rw.Flag {
		case "", "last", "break", "redirect", "permanent":
		default:
			errs = append(errs, fmt.Errorf("%s.rewrites[%d]: invalid flag %q (want last|break|redirect|permanent)", where, k, rw.Flag))
		}
	}

	if loc.Cache && loc.Root != "" {
		errs = append(errs, fmt.Errorf("%s: cache applies to proxy/fastcgi responses, not static 'root' locations", where))
	}
	errs = append(errs, validateLocationCachePolicy(loc, where)...)
	if loc.RateLimit != nil {
		errs = append(errs, validateRateLimit(*loc.RateLimit, where+".rate_limit", true)...)
	}
	if loc.Auth != nil {
		errs = append(errs, validateAuth(loc.Auth, where+".auth")...)
	}
	return errs
}

func isValidCookieTokenName(s string) bool {
	if len(s) == 0 || len(s) > MaxBypassCookieNameBytes {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') {
			continue
		}
		switch ch {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return true
}

func validateLocationCachePolicy(loc LocationConfig, where string) []error {
	cp := loc.CachePolicy
	if cp == nil {
		return nil
	}
	var errs []error
	pWhere := where + ".cache_policy"
	hasCacheableAction := (loc.ProxyPass != "" && !loc.GRPC) || loc.FastCGIPass != "" || loc.UWSGIPass != "" || loc.Plugin != ""
	if !hasCacheableAction || loc.Root != "" || loc.GRPC || loc.GRPCTranscode != nil || loc.Redirect != "" || loc.Return != 0 || loc.Deny {
		errs = append(errs, fmt.Errorf("%s: cache_policy applies only to cacheable location actions (proxy_pass without grpc, fastcgi_pass, uwsgi_pass, or handler plugin)", pWhere))
	}
	const maxCachePolicyDuration = Duration(100 * 365 * 24 * time.Hour)
	for _, check := range []struct {
		path  string
		value *Duration
	}{
		{pWhere + ".default_ttl", cp.DefaultTTL},
		{pWhere + ".max_ttl", cp.MaxTTL},
		{pWhere + ".stale_while_revalidate", cp.StaleWhileRevalidate},
		{pWhere + ".stale_if_error", cp.StaleIfError},
	} {
		if check.value != nil {
			if err := validateNonNegativeDuration(check.path, *check.value); err != nil {
				errs = append(errs, err)
			} else if *check.value > maxCachePolicyDuration {
				errs = append(errs, fmt.Errorf("%s: duration %s exceeds maximum of %s (100 years)", check.path, check.value.Std(), maxCachePolicyDuration.Std()))
			}
		}
	}
	if cp.DefaultTTL != nil && cp.MaxTTL != nil && *cp.DefaultTTL >= 0 && *cp.MaxTTL >= 0 && *cp.DefaultTTL > *cp.MaxTTL {
		errs = append(errs, fmt.Errorf("%s: default_ttl (%s) must not exceed max_ttl (%s)", pWhere, cp.DefaultTTL.Std(), cp.MaxTTL.Std()))
	}
	if cp.BypassAnyCookie && len(cp.BypassCookies) > 0 {
		errs = append(errs, fmt.Errorf("%s: bypass_any_cookie = true cannot be combined with bypass_cookies", pWhere))
	}
	if cp.ReloadPolicy != "" && cp.ReloadPolicy != "retain" && cp.ReloadPolicy != "invalidate" {
		errs = append(errs, fmt.Errorf("%s.reload_policy: %q must be \"retain\" or \"invalidate\"", pWhere, cp.ReloadPolicy))
	}
	if len(cp.BypassCookies) > MaxBypassCookies {
		errs = append(errs, fmt.Errorf("%s.bypass_cookies: %d cookie names exceeds maximum of %d", pWhere, len(cp.BypassCookies), MaxBypassCookies))
	}
	seen := make(map[string]int, len(cp.BypassCookies))
	for i, raw := range cp.BypassCookies {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || trimmed != raw || !isValidCookieTokenName(trimmed) {
			errs = append(errs, fmt.Errorf("%s.bypass_cookies[%d]: %q must be a non-empty HTTP cookie-name token (1..%d bytes, no surrounding whitespace)", pWhere, i, raw, MaxBypassCookieNameBytes))
			continue
		}
		lower := strings.ToLower(trimmed)
		if prevIdx, dup := seen[lower]; dup {
			errs = append(errs, fmt.Errorf("%s.bypass_cookies[%d]: %q duplicates %s.bypass_cookies[%d]", pWhere, i, raw, pWhere, prevIdx))
			continue
		}
		seen[lower] = i
	}
	return errs
}

// validateGRPCTranscode checks a gRPC-JSON transcoding block. The target must be
// a known upstream or a host:port, and exactly one descriptor source
// (descriptor_set file or use_reflection) must be configured. The descriptor
// file's existence is checked here; parsing it (which needs the protobuf runtime
// compiled in with the "grpc" tag) happens at handler build time.
func validateGRPCTranscode(g *GRPCTranscodeConfig, where string, upstreamNames map[string]int, checkFiles bool) []error {
	if g == nil {
		return nil
	}
	var errs []error
	if strings.TrimSpace(g.Target) == "" {
		errs = append(errs, fmt.Errorf("%s: target is required (upstream name or host:port)", where))
	} else if !strings.Contains(g.Target, ":") && upstreamNames[g.Target] == 0 {
		errs = append(errs, fmt.Errorf("%s: target %q is neither a known upstream nor a host:port", where, g.Target))
	}
	switch {
	case g.DescriptorSet == "" && !g.UseReflection:
		errs = append(errs, fmt.Errorf("%s: set exactly one of descriptor_set or use_reflection", where))
	case g.DescriptorSet != "" && g.UseReflection:
		errs = append(errs, fmt.Errorf("%s: descriptor_set and use_reflection are mutually exclusive", where))
	}
	if g.DescriptorSet != "" && checkFiles {
		if info, err := os.Stat(g.DescriptorSet); err != nil {
			errs = append(errs, fmt.Errorf("%s: descriptor_set %q: %v", where, g.DescriptorSet, err))
		} else if info.IsDir() {
			errs = append(errs, fmt.Errorf("%s: descriptor_set %q is a directory, not a file", where, g.DescriptorSet))
		}
	}
	switch strings.ToLower(strings.TrimSpace(g.StreamMode)) {
	case "", "ndjson", "sse":
	default:
		errs = append(errs, fmt.Errorf("%s: stream_mode %q must be \"ndjson\" or \"sse\"", where, g.StreamMode))
	}
	if size := g.MaxMessageSize.Bytes(); size < 0 || size > 16<<20 {
		errs = append(errs, fmt.Errorf("%s: max_message_size must be between 0 and 16 MiB", where))
	}
	if mapping := g.UnaryMapping; mapping != nil {
		field := where + ".unary_mapping"
		if g.DescriptorSet == "" || g.UseReflection {
			errs = append(errs, fmt.Errorf("%s: a file-backed descriptor_set is required", field))
		}
		if digest, err := hex.DecodeString(mapping.DescriptorSHA256); err != nil || len(digest) != 32 ||
			mapping.DescriptorSHA256 != strings.ToLower(mapping.DescriptorSHA256) {
			errs = append(errs, fmt.Errorf("%s.descriptor_sha256: must be a lowercase SHA-256 digest", field))
		}
		if mapping.Method == "" || !strings.HasPrefix(mapping.Path, "/") || strings.ContainsAny(mapping.Path, "*{}?#") {
			errs = append(errs, fmt.Errorf("%s: an HTTP method and a literal path are required", field))
		}
		if mapping.FromRPC == "" || mapping.ToRPC == "" || mapping.FromRPC == mapping.ToRPC {
			errs = append(errs, fmt.Errorf("%s: two distinct RPC names are required", field))
		}
	}
	return errs
}

// PluginMemoryPageSize is the size of one WebAssembly linear-memory page.
const PluginMemoryPageSize = 1 << 16

const pluginMemoryMaxPages = 1 << 16

// ValidatePluginMemoryLimit checks the page-rounded limit accepted by wazero.
func ValidatePluginMemoryLimit(limit Size) error {
	bytes := limit.Bytes()
	switch {
	case bytes < 0:
		return errors.New("memory_limit must not be negative")
	case bytes > 0 && bytes < PluginMemoryPageSize:
		return errors.New("memory_limit must be zero or at least 64 KiB")
	case bytes/PluginMemoryPageSize > pluginMemoryMaxPages:
		return errors.New("memory_limit must round down to at most 4 GiB")
	default:
		return nil
	}
}

// EffectivePluginMemoryPages returns the validated, page-rounded guest ceiling.
func EffectivePluginMemoryPages(limit Size) (uint32, error) {
	if err := ValidatePluginMemoryLimit(limit); err != nil {
		return 0, err
	}
	pages := uint32(limit.Bytes() / PluginMemoryPageSize)
	if pages == 0 {
		pages = 256
	}
	return pages, nil
}

// validatePlugins checks each [plugins.NAME] declaration: a valid type, exactly
// one module source (path or inline), a readable path when given, sane limits,
// and that the fetch capability comes with an allowed-hosts allowlist. Whether
// the "wasm" build tag is compiled in is reported when the plugin set is built.
func validatePlugins(plugins map[string]PluginConfig, checkFiles bool) []error {
	var errs []error
	for name, p := range plugins {
		where := fmt.Sprintf("[plugins.%s]", name)
		if strings.TrimSpace(name) == "" {
			errs = append(errs, errors.New("[plugins]: plugin name must not be empty"))
		}
		if strings.ContainsRune(name, '\x00') {
			// The KV namespace is name + NUL + key. A NUL in a name
			// would let two plugin namespaces overlap.
			errs = append(errs, errors.New("[plugins]: plugin name must not contain NUL"))
		}
		switch strings.TrimSpace(p.Type) {
		case "", "middleware", "handler":
		default:
			errs = append(errs, fmt.Errorf("%s: invalid type %q (want middleware|handler)", where, p.Type))
		}
		switch p.ABI {
		case "", PluginABIV1, PluginABIV2:
		default:
			errs = append(errs, fmt.Errorf("%s: invalid abi %q (want %s|%s)", where, p.ABI, PluginABIV1, PluginABIV2))
		}
		// jul-abi/v2 reports body lengths as i32, and a buffered response is
		// held in host memory, so the response-phase bound is capped at 1 GiB.
		if p.ABI == PluginABIV2 && p.MaxResponseBody.Bytes() > MaxPluginV2ResponseBody {
			errs = append(errs, fmt.Errorf("%s: max_response_body must not exceed 1g for %s", where, PluginABIV2))
		}
		hasPath := strings.TrimSpace(p.Path) != ""
		hasInline := strings.TrimSpace(p.Inline) != ""
		switch {
		case hasPath && hasInline:
			errs = append(errs, fmt.Errorf("%s: set exactly one of path or inline, not both", where))
		case !hasPath && !hasInline:
			errs = append(errs, fmt.Errorf("%s: a module source is required (set path or inline)", where))
		}
		if hasPath && checkFiles {
			if info, err := os.Stat(p.Path); err != nil {
				errs = append(errs, fmt.Errorf("%s: path %q: %v", where, p.Path, err))
			} else if info.IsDir() {
				errs = append(errs, fmt.Errorf("%s: path %q is a directory, not a .wasm file", where, p.Path))
			}
		}
		if err := ValidatePluginMemoryLimit(p.MemoryLimit); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", where, err))
		}
		if p.Timeout.Std() < 0 {
			errs = append(errs, fmt.Errorf("%s: timeout must not be negative", where))
		}
		if p.Fetch && len(p.AllowedHosts) == 0 {
			errs = append(errs, fmt.Errorf("%s: fetch is enabled but allowed_hosts is empty (an allowlist is required)", where))
		}
		if p.MaxRequestBody.Bytes() < 0 {
			errs = append(errs, fmt.Errorf("%s: max_request_body must not be negative", where))
		}
		if p.MaxResponseBody.Bytes() < 0 {
			errs = append(errs, fmt.Errorf("%s: max_response_body must not be negative", where))
		}
		if p.MaxFetchResponse.Bytes() < 0 {
			errs = append(errs, fmt.Errorf("%s: max_fetch_response must not be negative", where))
		}
		if p.FetchTimeout.Std() < 0 {
			errs = append(errs, fmt.Errorf("%s: fetch_timeout must not be negative", where))
		}
		if p.KVMaxEntries < 0 {
			errs = append(errs, fmt.Errorf("%s: kv_max_entries must not be negative", where))
		}
		if p.MaxInstances < 0 {
			errs = append(errs, fmt.Errorf("%s: max_instances must not be negative", where))
		}
		if p.KVMaxBytes.Bytes() < 0 {
			errs = append(errs, fmt.Errorf("%s: kv_max_bytes must not be negative", where))
		}
		if _, err := ParseSHA256Pin(p.SHA256); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", where, err))
		}
	}
	return errs
}

// Plugin ABI identifiers accepted by plugins.*.abi.
const (
	PluginABIV1 = "jul-abi/v1"
	PluginABIV2 = "jul-abi/v2"
)

// MaxPluginV2ResponseBody bounds max_response_body for jul-abi/v2 plugins.
const MaxPluginV2ResponseBody = 1 << 30

// EffectivePluginABI returns the ABI a declaration selects; empty means v1.
func EffectivePluginABI(p PluginConfig) string {
	if p.ABI == "" {
		return PluginABIV1
	}
	return p.ABI
}

// ParseSHA256Pin validates a plugins.*.sha256 pin and returns it as 64
// lowercase hex digits. The "sha256:" prefix Jul uses when it reports a digest
// is accepted so a reported digest can be pasted back as a pin. An empty pin is
// valid and means no pin.
func ParseSHA256Pin(pin string) (string, error) {
	s := strings.TrimSpace(pin)
	if s == "" {
		return "", nil
	}
	s = strings.ToLower(strings.TrimPrefix(strings.ToLower(s), "sha256:"))
	if len(s) != 64 {
		return "", fmt.Errorf("sha256 must be 64 hexadecimal digits, got %d characters", len(s))
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", errors.New("sha256 must contain only hexadecimal digits")
		}
	}
	return s, nil
}

// validatePluginRef checks that a referenced plugin name exists and has the
// expected type (middleware or handler).
func validatePluginRef(plugins map[string]PluginConfig, name, wantType, where string) []error {
	if strings.TrimSpace(name) == "" {
		return []error{fmt.Errorf("%s: plugin name must not be empty", where)}
	}
	p, ok := plugins[name]
	if !ok {
		return []error{fmt.Errorf("%s: references unknown plugin %q (declare it under [plugins.%s])", where, name, name)}
	}
	got := strings.TrimSpace(p.Type)
	if got == "" {
		got = "middleware"
	}
	if got != wantType {
		return []error{fmt.Errorf("%s: plugin %q has type %q but a %q plugin is required here", where, name, got, wantType)}
	}
	return nil
}

// validateProxyPass checks the proxy_pass target form and, for upstream
// references, that the named upstream exists.
func validateProxyPass(pass, where string, upstreamNames map[string]int) []error {
	u, err := url.Parse(pass)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return []error{fmt.Errorf("%s: invalid proxy_pass %q (want http(s)://host:port or http://upstream-name)", where, pass)}
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return []error{fmt.Errorf("%s: proxy_pass scheme %q must be http or https", where, u.Scheme)}
	}
	// A host without a port that is not a known upstream and not an IP looks
	// like an upstream reference typo.
	if !strings.Contains(u.Host, ":") && upstreamNames[u.Host] == 0 && !strings.Contains(u.Host, ".") {
		return []error{fmt.Errorf("%s: proxy_pass references unknown upstream %q", where, u.Host)}
	}
	// Reject embedded credentials so secrets are not stored in the config file
	// and do not leak through search projections.
	if u.User != nil {
		return []error{fmt.Errorf("%s: proxy_pass must not contain credentials (use headers or TLS for authentication)", where)}
	}
	return nil
}

// validateCGIPass checks a fastcgi_pass or uwsgi_pass target.
//
// A bare name that matches no upstream used to be accepted and then dialled as
// the TCP host "name", because the address parser's default branch treats
// anything without a recognised prefix as a TCP address. The result was a
// runtime failure with no configuration error anywhere. A target must now be a
// known upstream or an address that is unambiguously one.
func validateCGIPass(field, pass, where string, upstreamNames map[string]int) []error {
	pass = strings.TrimSpace(pass)
	if pass == "" {
		return []error{fmt.Errorf("%s.%s: must not be empty", where, field)}
	}
	if _, ok := upstreamNames[pass]; ok {
		return nil
	}
	if strings.HasPrefix(pass, "unix:") {
		if strings.TrimPrefix(pass, "unix:") == "" {
			return []error{fmt.Errorf("%s.%s: unix socket path is empty", where, field)}
		}
		return nil
	}
	addr := strings.TrimPrefix(pass, "tcp://")
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return []error{fmt.Errorf("%s.%s: %q is neither a configured upstream name nor a host:port, unix: or tcp:// address", where, field, pass)}
	}
	return nil
}
