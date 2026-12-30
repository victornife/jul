// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build importer

package nginx

import (
	"strconv"
	"strings"
	"time"

	"jul/internal/config"

	ngx "github.com/tufanbarisyildirim/gonginx/config"
)

// translator accumulates a Report while walking an nginx directive tree.
type translator struct {
	report     Report
	httpIdioms idiomScope
	// httpRealIP is the http-level realip scope, inherited by every server
	// block exactly as nginx inherits the directives.
	httpRealIP realIPPolicy
	// httpCache is the single globally-resolved proxy_cache zone/TTL for the
	// whole http block, computed once before any server is translated.
	httpCache httpCacheResolution
}

// Translate converts a parsed nginx configuration into a Jul.IA configuration,
// returning the result alongside a Report of what was and was not translated.
// source labels the input (a file path) for the report header.
func Translate(src *ngx.Config, source string) (out *config.Config, rep *Report) {
	t := &translator{report: Report{Source: source}}
	out = &config.Config{}
	rep = &t.report
	defer func() {
		// The tree is already parsed and well-formed, but a best-effort
		// migration tool must never crash on an unusual shape: degrade to a
		// note and return whatever was translated so far.
		if r := recover(); r != nil {
			t.report.note("internal error during translation: %v (output may be incomplete)", r)
		}
	}()

	for _, d := range topLevelDirectives(src) {
		switch d.GetName() {
		case "http":
			t.translateHTTP(d, out)
			// The trusted-proxy policy is listener scoped, so it can only be
			// resolved once every server block on an address is known.
			t.hoistClientAddress(out)
		case "stream":
			t.translateStream(d, out)
		case "mail":
			t.report.skip(d, "the mail module is not supported")
		case "include":
			t.report.skip(d, "include not followed; import each included file separately")
		default:
			if !isIgnorableProcessDirective(d.GetName()) {
				t.report.skip(d, "unsupported top-level directive")
			}
		}
	}
	return out, rep
}

// translateHTTP walks the directives inside an http block.
func (t *translator) translateHTTP(d ngx.IDirective, out *config.Config) {
	kids := httpChildren(d)
	t.httpIdioms = t.resolveIdioms(kids, idiomScope{})
	out.MIME = t.httpIdioms.mime
	// realip directives are collected first: httpChildren yields the server
	// blocks before their sibling directives, so a server would otherwise be
	// translated before the http-level policy it inherits has been seen.
	for _, c := range kids {
		if isRealIPDirective(c.GetName()) {
			t.realIPDirective(c.GetName(), paramValues(c), c.GetLine(), &t.httpRealIP)
		}
	}
	// The cache zone/TTL resolution likewise has to see the whole http block
	// (every server and location) before any single location's proxy_cache
	// reference can be judged, so it also runs before the main pass below.
	t.httpCache = t.resolveHTTPCache(kids)
	t.applyHTTPCacheConfig(out)
	for _, c := range kids {
		switch c.GetName() {
		case "server":
			t.translateServer(c, out)
		case "upstream":
			t.translateUpstream(c, out)
		case "expires", "types", "default_type":
			// consumed by the scope pre-pass
		case "gzip_types":
			if cap, _ := classifyIdiom(ContextHTTP, c, walkFacts{}); cap.class == AssessmentSupported {
				out.Compression.Types = appendGZIPTypes(out.Compression.Types, paramValues(c))
			} else {
				t.report.skip(c, "gzip_types contains an unsupported media type")
			}
		case "gzip":
			if isOn(paramValues(c)) {
				out.Compression.Enabled = config.Bool(true)
			}
		case "include":
			t.report.skip(c, "include not followed; import each included file separately")
		case "map", "geo", "split_clients":
			t.report.skip(c, c.GetName()+" blocks are not supported")
		case "proxy_cache_path", "proxy_cache_valid", "proxy_cache_lock", "proxy_cache_lock_timeout", "proxy_cache_lock_age":
			// consumed by the cache pre-pass above
		default:
			if isRealIPDirective(c.GetName()) {
				continue // consumed in the pre-pass above
			}
			t.report.skip(c, "unsupported http-level directive")
		}
	}
}

// translateServer converts one server block into a config.ServerConfig.
func (t *translator) translateServer(d ngx.IDirective, out *config.Config) {
	var s config.ServerConfig
	scope := t.resolveIdioms(children(d), t.httpIdioms)
	s.MIME = scope.mime
	var realIP realIPPolicy
	var tls config.TLSConfig
	hasTLS := false
	listenProxyProtocol := false
	var serverRoot string
	var serverIndex []string
	var serverReturn []string
	serverReturnLine := 0
	var clientAuthMode string
	var clientAuthCAFile string
	var clientAuthCRLFile string
	clientAuthLine := 0
	// Static defaults are sibling-scoped, not declaration-order scoped.
	for _, c := range children(d) {
		p := paramValues(c)
		if c.GetName() == "root" && len(p) > 0 {
			serverRoot = p[0]
		}
		if c.GetName() == "index" && len(p) > 0 {
			serverIndex = p
		}
	}

	for _, c := range children(d) {
		cp := paramValues(c)
		switch c.GetName() {
		case "listen":
			listen, ssl := parseListen(cp)
			if hasListenToken(cp, "proxy_protocol") {
				listenProxyProtocol = true
			}
			if listen == "" {
				t.report.skip(c, "unsupported listen address (e.g. a unix socket)")
			} else if s.Listen == "" {
				s.Listen = listen
				// A TLS listener negotiates HTTP/2 automatically via ALPN (no
				// distinct Jul knob - see the "approximated" disposition for
				// http2 alongside ssl), but a cleartext listener needs h2c
				// explicitly enabled to accept HTTP/2 without TLS at all,
				// which is what grpc_pass's grpc:// (h2c) scheme requires a
				// client be able to speak to Jul directly.
				if !ssl && hasListenToken(cp, "http2") {
					s.H2C = true
				}
			} else if listen != s.Listen {
				t.report.note("server line %d: extra listen %q dropped; one Jul.IA server block binds a single address (kept %q)", c.GetLine(), listen, s.Listen)
			}
			if ssl {
				hasTLS = true
				tls.Enabled = true
			}
		case "expires", "types", "default_type":
			// consumed by the scope pre-pass
		case "client_max_body_size":
			if len(cp) == 1 {
				var size config.Size
				if size.UnmarshalText([]byte(cp[0])) == nil && size > 0 {
					s.ClientMaxBodySize = size
					break
				}
			}
			t.report.skip(c, "client_max_body_size requires a positive size; zero/unlimited is not representable")
		case "server_name":
			for _, n := range cp {
				if n != "_" && n != "" {
					s.ServerNames = append(s.ServerNames, n)
				}
			}
		case "root":
			if len(cp) > 0 {
				serverRoot = cp[0]
			}
		case "index":
			if len(cp) > 0 {
				serverIndex = cp
			}
		case "location":
			if loc, ok := t.translateLocation(c, serverRoot, serverIndex, scope); ok {
				s.Locations = append(s.Locations, loc)
			}
		case "ssl_certificate":
			if len(cp) > 0 {
				tls.Cert = cp[0]
				hasTLS = true
				tls.Enabled = true
			}
		case "ssl_certificate_key":
			if len(cp) > 0 {
				tls.Key = cp[0]
				hasTLS = true
				tls.Enabled = true
			}
		case "ssl_protocols":
			if mv := minTLSFrom(cp, &t.report, c.GetLine()); mv != "" {
				tls.MinVersion = mv
				hasTLS = true
			}
		case "send_timeout":
			if len(cp) == 1 {
				if duration, ok := parseNginxDuration(cp[0]); ok && duration >= 0 {
					s.SendTimeout = duration
					break
				}
			}
			t.report.skip(c, "send_timeout is not a representable non-negative duration")
		case "ssl_verify_client":
			if len(cp) > 0 {
				clientAuthMode = strings.ToLower(strings.TrimSpace(cp[0]))
				clientAuthLine = c.GetLine()
			}
		case "ssl_client_certificate":
			if len(cp) > 0 {
				clientAuthCAFile = strings.TrimSpace(cp[0])
			}
		case "ssl_crl":
			if len(cp) > 0 {
				clientAuthCRLFile = strings.TrimSpace(cp[0])
			}
		case "ssl_verify_depth", "ssl_trusted_certificate":
			// no Jul equivalent knob; already reported ignored by the assessment
		case "proxy_cache_valid", "proxy_cache_lock", "proxy_cache_lock_timeout", "proxy_cache_lock_age":
			// consumed by the http-level cache pre-pass in translateHTTP
		case "return":
			serverReturn = cp
			serverReturnLine = c.GetLine()
		case "if", "rewrite":
			t.report.skip(c, "server-level "+c.GetName()+" is not translated; port it manually")
		default:
			if t.realIPDirective(c.GetName(), cp, c.GetLine(), &realIP) {
				continue
			}
			t.report.skip(c, "unsupported server-level directive")
		}
	}

	// A server-level `return` applies to every request: synthesize a catch-all.
	if len(serverReturn) > 0 {
		if len(s.Locations) > 0 {
			t.report.note("server return at line %d: synthesized a catch-all '/' but nginx evaluates a server-level return before locations; Jul.IA gives matching locations precedence, so verify the intended order", serverReturnLine)
		}
		loc := config.LocationConfig{Match: config.MatchConfig{Type: "prefix", Path: "/"}, Expires: scope.expires}
		applyReturn(&loc, serverReturn, &t.report, serverReturnLine)
		s.Locations = append(s.Locations, loc)
		t.report.Locations++
	}

	// A server-level root with no location serving "/" is exposed at "/".
	if serverRoot != "" && !hasRootPathLocation(s.Locations) {
		loc := config.LocationConfig{
			Match:   config.MatchConfig{Type: "prefix", Path: "/"},
			Root:    serverRoot,
			Expires: scope.expires,
		}
		if len(serverIndex) > 0 {
			loc.Index = serverIndex
		}
		s.Locations = append(s.Locations, loc)
		t.report.Locations++
	}

	t.applyClientAuth(&tls, clientAuthMode, clientAuthCAFile, clientAuthCRLFile, clientAuthLine)

	if s.Listen == "" {
		if hasTLS {
			s.Listen = ":443"
		} else {
			s.Listen = ":80"
		}
	}
	if hasTLS {
		s.TLS = &tls
	}
	mergedRealIP := t.httpRealIP.merge(realIP)
	if mergedRealIP.wantsProxyProtocolIdentity() {
		t.applyHTTPProxyProtocolIdentity(&s, listenProxyProtocol, mergedRealIP)
	} else {
		s.ClientAddress = t.clientAddressFrom(mergedRealIP)
	}
	out.Servers = append(out.Servers, s)
	t.report.Servers++
}

// translateLocation converts one location block. serverRoot/serverIndex are the
// inherited static-file defaults from the enclosing server. ok is false when the
// location could not be represented (and was reported instead).
func (t *translator) translateLocation(d ngx.IDirective, serverRoot string, serverIndex []string, inherited ...idiomScope) (config.LocationConfig, bool) {
	mod, path, ok := locationModifierAndPath(d)
	if !ok {
		t.report.skipNamed("location", d.GetLine(), "could not parse the location match")
		return config.LocationConfig{}, false
	}
	if strings.HasPrefix(path, "@") {
		t.report.skipNamed("location "+path, d.GetLine(), "named locations are not supported")
		return config.LocationConfig{}, false
	}
	match, mok := matchConfig(mod, path, &t.report, d.GetLine())
	if !mok {
		t.report.skipNamed("location "+path, d.GetLine(), "unsupported location match")
		return config.LocationConfig{}, false
	}

	parent := idiomScope{}
	if len(inherited) > 0 {
		parent = inherited[0]
	}
	scope := t.resolveIdioms(children(d), parent)
	loc := config.LocationConfig{Match: match, Expires: scope.expires, MIME: scope.mime}
	webSocket := exactWebSocket(children(d))
	hasProxyPass := locationHasProxyPass(children(d))
	root := serverRoot
	index := serverIndex

	// Jul exposes HTTP-over-Unix through a named upstream only. NGINX also
	// accepts direct Unix proxy_pass spellings; translating one verbatim would
	// produce a Jul configuration that looks valid to the importer but is
	// intentionally unsupported by the runtime. Fail this location closed and
	// leave an actionable, source-located finding instead.
	for _, c := range children(d) {
		if c.GetName() != "proxy_pass" {
			continue
		}
		cp := paramValues(c)
		if len(cp) > 0 && isDirectUnixProxyPass(cp[0]) {
			t.report.skip(c, "direct Unix proxy_pass is not representable; create a named [[upstreams]] entry with servers = [\"unix:/path/to/socket.sock\"] and proxy_pass = \"http://<upstream-name>\"")
			return config.LocationConfig{}, false
		}
	}

	for _, c := range children(d) {
		cp := paramValues(c)
		switch c.GetName() {
		case "expires", "types", "default_type":
			// consumed by the scope pre-pass
		case "proxy_http_version", "proxy_set_header":
			if !webSocket || c.GetName() == "proxy_set_header" && (len(cp) == 0 || !strings.EqualFold(cp[0], "Upgrade") && !strings.EqualFold(cp[0], "Connection")) {
				t.report.skip(c, "only the complete static WebSocket upgrade trio is recognized")
			}
		case "proxy_buffering":
			if len(cp) == 1 && cp[0] == "off" {
				loc.ProxyBuffering = config.Bool(false)
			} else {
				t.report.skip(c, "only proxy_buffering off is translated")
			}
		case "proxy_pass":
			if len(cp) > 0 {
				loc.ProxyPass = translateProxyPass(cp[0], &t.report, c.GetLine())
			}
		case "proxy_connect_timeout":
			if len(cp) > 0 {
				if d, ok := parseNginxDuration(cp[0]); ok {
					loc.ProxyConnectTimeout = d
				} else {
					t.report.skip(c, "proxy_connect_timeout is not a representable duration")
				}
			}
		case "proxy_read_timeout":
			if len(cp) > 0 {
				if d, ok := parseNginxDuration(cp[0]); ok {
					loc.ProxyReadTimeout = d
				} else {
					t.report.skip(c, "proxy_read_timeout is not a representable duration")
				}
			}
		case "proxy_send_timeout":
			if len(cp) > 0 {
				if d, ok := parseNginxDuration(cp[0]); ok {
					loc.ProxySendTimeout = d
				} else {
					t.report.skip(c, "proxy_send_timeout is not a representable duration")
				}
			}
		case "send_timeout":
			if len(cp) == 1 {
				if duration, ok := parseNginxDuration(cp[0]); ok && duration >= 0 {
					loc.SendTimeout = &duration
					break
				}
			}
			t.report.skip(c, "send_timeout is not a representable non-negative duration")
		case "proxy_next_upstream_tries":
			if len(cp) > 0 {
				// nginx counts the first attempt plus retries as "tries" (0
				// means unlimited, 1 means no retry). Jul's retry_attempts
				// counts only the retries after the first, and 0 means
				// "inherit the pool default" rather than an explicit zero -
				// so only an explicit bound of 2 or more translates without
				// silently colliding with that inherit sentinel.
				if n, err := strconv.Atoi(cp[0]); err == nil && n >= 2 {
					if loc.Resilience == nil {
						loc.Resilience = &config.LocationResilienceConfig{}
					}
					loc.Resilience.RetryAttempts = n - 1
				} else {
					t.report.skip(c, "proxy_next_upstream_tries is only translated for an explicit bound of 2 or more; 0 (unlimited) and 1 (no retry) cannot be distinguished from Jul's retry_attempts=0, which means \"inherit the pool default\"")
				}
			}
		case "proxy_next_upstream":
			if !hasProxyPass {
				t.report.skip(c, "proxy_next_upstream requires proxy_pass in the same location; non-HTTP-proxy locations do not apply HTTP retry_on")
			} else if statuses, reason, ok := parseProxyNextUpstream(cp); ok {
				if loc.Resilience == nil {
					loc.Resilience = &config.LocationResilienceConfig{}
				}
				retryOn := append([]string(nil), statuses...)
				loc.Resilience.RetryOn = &retryOn
			} else {
				t.report.skip(c, reason)
			}
		case "fastcgi_pass":
			if len(cp) > 0 {
				loc.FastCGIPass = cp[0]
			}
		case "fastcgi_param":
			if len(cp) < 2 || strings.TrimSpace(cp[0]) == "" {
				t.report.skip(c, "fastcgi_param requires a name and a value")
				continue
			}
			if strings.Contains(cp[1], "$") {
				t.report.skip(c, "variable-derived fastcgi_param values are not translated; Jul's fastcgi_params is a static map")
				continue
			}
			if loc.FastCGIParams == nil {
				loc.FastCGIParams = map[string]string{}
			}
			loc.FastCGIParams[cp[0]] = cp[1]
		case "uwsgi_pass":
			if len(cp) > 0 {
				loc.UWSGIPass = cp[0]
			}
		case "uwsgi_param":
			t.report.skip(c, "Jul has no per-parameter uWSGI configuration equivalent")
		case "grpc_pass":
			if len(cp) == 0 || strings.TrimSpace(cp[0]) == "" {
				t.report.skip(c, "grpc_pass target is missing")
				continue
			}
			target := strings.TrimSpace(cp[0])
			if strings.Contains(target, "$") {
				t.report.skip(c, "variable-derived grpc_pass targets are not translated")
				continue
			}
			if strings.Contains(strings.ToLower(target), "unix:") {
				t.report.skip(c, "direct Unix grpc_pass is not representable; create a named [[upstreams]] entry with servers = [\"unix:/path/to/socket.sock\"] and proxy_pass = \"http://<upstream-name>\", grpc = true")
				continue
			}
			rewritten, recognized := normalizeGRPCPassScheme(target)
			if !recognized {
				t.report.skip(c, "grpc_pass scheme is not representable; only grpc:// (h2c), grpcs:// (HTTP/2+TLS), or a bare upstream/host name are translated")
				continue
			}
			loc.ProxyPass = translateProxyPass(rewritten, &t.report, c.GetLine())
			loc.GRPC = true
		case "root":
			if len(cp) > 0 {
				root = cp[0]
			}
		case "alias":
			if len(cp) > 0 {
				root = cp[0]
				t.report.note("location %s at line %d: alias mapped to root (path semantics differ slightly)", path, c.GetLine())
			}
		case "index":
			if len(cp) > 0 {
				index = cp
			}
		case "try_files":
			loc.TryFiles = cp
		case "return":
			applyReturn(&loc, cp, &t.report, c.GetLine())
		case "rewrite":
			applyRewrite(&loc, cp, &t.report, c.GetLine())
		case "add_header":
			t.applyAddHeader(&loc, cp, c.GetLine())
		case "limit_except":
			t.applyLimitExcept(&loc, c, cp)
		case "proxy_cache":
			if len(cp) > 0 {
				t.applyProxyCache(&loc, cp[0])
			}
		case "proxy_cache_valid", "proxy_cache_lock", "proxy_cache_lock_timeout", "proxy_cache_lock_age":
			// consumed by the http-level cache pre-pass in translateHTTP
		case "if":
			t.report.skip(c, "location-level if is not translated")
		default:
			t.report.skip(c, "unsupported location-level directive")
		}
	}

	// Reject a CORS policy the importer itself assembled but that Jul.IA's
	// stricter model forbids outright (ADR 0018 §9: allow_credentials is
	// incompatible with the "*" wildcard origin) — nginx enforces no such
	// rule, so a hand-rolled CORS block can combine them without nginx ever
	// objecting. Emitting it anyway would fail config.Validate at import time
	// for the whole file; back off this one location's CORS instead, the
	// same "degrade to a note, never emit something known-broken" principle
	// the top-level recover() already applies to unexpected panics.
	if loc.CORS != nil && loc.CORS.AllowCredentials && containsStar(loc.CORS.AllowedOrigins) {
		t.report.skipNamed("add_header Access-Control-*", d.GetLine(), "Access-Control-Allow-Origin \"*\" together with Access-Control-Allow-Credentials is not representable (ADR 0018 §9 forbids the combination Jul.IA would otherwise emit); port this CORS policy manually")
		loc.CORS = nil
	}

	// Inherited root/index apply only to static locations (no other action).
	if loc.ProxyPass == "" && loc.FastCGIPass == "" && loc.UWSGIPass == "" && loc.Return == 0 && loc.Redirect == "" {
		if root != "" {
			loc.Root = root
		}
		if len(index) > 0 {
			loc.Index = index
		}
	}
	if loc.Resilience != nil && loc.Resilience.RetryOn != nil && !config.LocationUsesHTTPProxy(loc) {
		t.report.skipNamed("proxy_next_upstream", d.GetLine(), "proxy_next_upstream requires an exclusive HTTP proxy_pass target in the same location")
		loc.Resilience.RetryOn = nil
		if loc.Resilience.MaxConnectionsPerBackend == 0 &&
			loc.Resilience.RetryAttempts == 0 &&
			loc.Resilience.RetryDeadline == 0 &&
			loc.Resilience.RetryBackoffInitial == 0 &&
			loc.Resilience.RetryBackoffMax == 0 {
			loc.Resilience = nil
		}
	}

	t.report.Locations++
	return loc, true
}

// applyAddHeader maps `add_header NAME VALUE always;` to a response_headers
// `add` operation, or to the location's CORS policy when NAME is one of the
// Access-Control-* set. Without the `always` flag nginx skips the header on
// 3xx/4xx/5xx responses while Jul.IA's response_headers always applies it —
// translating that case would silently widen where the header appears on
// error paths (the same reasoning docs/nginx-importer.md already gives for
// why add_header was unconditionally skipped before this), so it is reported
// instead of guessed. A value referencing an nginx variable (e.g. the common
// `$http_origin` reflection idiom) is never translated: Jul.IA response-header
// and CORS-origin values are static, and reflecting an arbitrary request
// header back as an allowed origin is exactly the silent-widening this
// importer must never perform.
func (t *translator) applyAddHeader(loc *config.LocationConfig, params []string, line int) {
	if len(params) < 2 {
		t.report.skipNamed("add_header", line, "malformed add_header")
		return
	}
	name, value := params[0], params[1]
	always := len(params) > 2 && params[2] == "always"
	if !always {
		t.report.skipNamed("add_header "+name, line, `no "always" flag: nginx skips this header on 3xx/4xx/5xx responses, but response_headers always applies it — translating would silently widen where it appears on error responses`)
		return
	}
	value = unquoteHeaderValue(value)
	if strings.Contains(value, "$") {
		t.report.skipNamed("add_header "+name, line, "value references an nginx variable; Jul.IA response-header/CORS values must be static")
		return
	}
	if field := corsHeaderField(name); field != "" {
		t.applyCORSHeader(loc, field, value, line)
		return
	}
	loc.ResponseHeaders = append(loc.ResponseHeaders, config.ResponseHeaderOp{Op: "add", Name: name, Value: &value})
}

// corsHeaderField reports which CORSConfig field an Access-Control-* header
// name populates, or "" when name is not one of the six recognized headers.
func corsHeaderField(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "access-control-allow-origin":
		return "allow_origin"
	case "access-control-allow-methods":
		return "allow_methods"
	case "access-control-allow-headers":
		return "allow_headers"
	case "access-control-expose-headers":
		return "expose_headers"
	case "access-control-allow-credentials":
		return "allow_credentials"
	case "access-control-max-age":
		return "max_age"
	default:
		return ""
	}
}

// applyCORSHeader folds one recognized Access-Control-* header into the
// location's CORS policy, creating it enabled on first use. This is the "safe
// common CORS form" #147 §7 asks for: a set of always-applied, static-value
// Access-Control-* headers with no request-conditional if/variable gating —
// exactly what a hand-rolled static CORS block looks like, and nothing an
// operator would need to review to confirm the intent.
func (t *translator) applyCORSHeader(loc *config.LocationConfig, field, value string, line int) {
	if loc.CORS == nil {
		loc.CORS = &config.CORSConfig{Enabled: true}
	}
	switch field {
	case "allow_origin":
		loc.CORS.AllowedOrigins = []string{value}
	case "allow_methods":
		loc.CORS.AllowedMethods = splitCommaList(value)
	case "allow_headers":
		loc.CORS.AllowedHeaders = splitCommaList(value)
	case "expose_headers":
		loc.CORS.ExposedHeaders = splitCommaList(value)
	case "allow_credentials":
		loc.CORS.AllowCredentials = strings.EqualFold(strings.TrimSpace(value), "true")
	case "max_age":
		if secs, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && secs >= 0 {
			d := config.Duration(time.Duration(secs) * time.Second)
			loc.CORS.MaxAge = &d
		} else {
			t.report.skipNamed("add_header Access-Control-Max-Age", line, "value is not a non-negative whole number of seconds")
		}
	}
}

// splitCommaList splits an nginx header value like "GET, POST, OPTIONS" into
// trimmed, non-empty tokens — the conventional way a single quoted add_header
// value carries a list.
func splitCommaList(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// containsStar reports whether origins is exactly the unconditional wildcard.
func containsStar(origins []string) bool {
	for _, o := range origins {
		if o == "*" {
			return true
		}
	}
	return false
}

// unquoteHeaderValue strips one matching pair of surrounding quotes from an
// nginx directive argument. gonginx's parameter values retain literal quote
// characters (needed to preserve embedded whitespace/commas during parsing),
// which header and CORS values are almost always wrapped in.
func unquoteHeaderValue(s string) string {
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

// applyLimitExcept maps `limit_except METHODS { deny all; }` (or `{ return
// 403; }`) onto the location's own method predicate — the common, idiomatic
// shape, which restricts the location to exactly the listed methods for every
// other request. Any other content inside limit_except (a directive that
// would apply only to the non-listed methods, rather than a bare denial) has
// no single-location representation in Jul.IA's model — a location either
// matches a method or it does not, with one action — so it is reported
// instead of guessed.
func (t *translator) applyLimitExcept(loc *config.LocationConfig, d ngx.IDirective, params []string) {
	if len(params) == 0 {
		t.report.skip(d, "limit_except with no methods")
		return
	}
	kids := children(d)
	if len(kids) != 1 || !isDenyAllOrReturn403(kids[0]) {
		t.report.skip(d, "limit_except body is not a bare denial (deny all / return 403); Jul.IA has no per-method directive override within one location")
		return
	}
	if loc.Match.Methods != nil {
		t.report.skip(d, "location already has a method constraint; limit_except not merged")
		return
	}
	loc.Match.Methods = append([]string(nil), params...)
	t.report.note("limit_except at line %d: mapped to match.methods; nginx returns 403 for other methods, Jul.IA makes the route not match them at all (404 via any other location, or the server's own default) — verify this is an acceptable difference", d.GetLine())
}

// isDenyAllOrReturn403 reports whether d is exactly "deny all;" or a "return
// 403 ...;" — the two idiomatic ways limit_except denies the other methods.
func isDenyAllOrReturn403(d ngx.IDirective) bool {
	ps := paramValues(d)
	switch d.GetName() {
	case "deny":
		return len(ps) == 1 && ps[0] == "all"
	case "return":
		return len(ps) > 0 && ps[0] == "403"
	default:
		return false
	}
}

// translateUpstream converts an upstream block into a config.UpstreamConfig,
// preserving per-server weights and mapping the balancing method.
func (t *translator) translateUpstream(d ngx.IDirective, out *config.Config) {
	name, servers, others := upstreamFrom(d)
	if name == "" {
		t.report.skip(d, "upstream block without a name")
		return
	}
	u := config.UpstreamConfig{Name: name}
	strategy := "round_robin"
	weighted := false
	var maxFailsValues []int
	var failTimeoutValues []config.Duration
	for _, s := range servers {
		if s.addr == "" {
			continue
		}
		if s.down {
			t.report.note("upstream %s: server %s (line %d) is marked down and was omitted", name, s.addr, s.line)
			continue
		}
		if s.backup {
			t.report.skipNamed("upstream server backup", s.line,
				"standby is emitted as a regular backend and can receive traffic while primary backends are healthy")
		}
		u.Servers = append(u.Servers, config.UpstreamServer{Address: s.addr, Weight: s.weight})
		if s.weight > 1 {
			weighted = true
		}
		if s.hasMaxFails {
			maxFailsValues = append(maxFailsValues, s.maxFails)
		}
		if s.hasFailTimeout {
			failTimeoutValues = append(failTimeoutValues, s.failTimeout)
		}
	}
	// nginx's max_fails/fail_timeout are per-backend; Jul's circuit breaker is
	// upstream-wide (config.ResilienceConfig has one MaxFails/FailTimeout for
	// the whole pool). Only when every backend that specifies a given knob
	// agrees on the same value is it representable without silently picking
	// one backend's threshold over another's; a disagreement leaves that one
	// knob at Jul's own upstream-wide default instead of guessing. The two
	// knobs are resolved independently since nginx allows either to vary
	// without the other.
	if allSameInt(maxFailsValues) {
		if len(maxFailsValues) > 0 {
			if u.Resilience == nil {
				u.Resilience = &config.ResilienceConfig{}
			}
			u.Resilience.MaxFails = maxFailsValues[0]
		}
	} else {
		t.report.note("upstream %s: backends declare different max_fails values; Jul's circuit breaker is upstream-wide, so its own default was kept instead of one backend's threshold", name)
	}
	if allSameDuration(failTimeoutValues) {
		if len(failTimeoutValues) > 0 {
			if u.Resilience == nil {
				u.Resilience = &config.ResilienceConfig{}
			}
			u.Resilience.FailTimeout = failTimeoutValues[0]
		}
	} else {
		t.report.note("upstream %s: backends declare different fail_timeout values; Jul's circuit breaker is upstream-wide, so its own default was kept instead of one backend's threshold", name)
	}
	for _, o := range others {
		switch o.GetName() {
		case "least_conn":
			strategy = "least_conn"
			u.Hash = nil
		case "ip_hash":
			strategy = "consistent_hash"
			u.Hash = &config.HashConfig{Key: config.HashKeyClientIP}
			t.report.note("upstream %s: ip_hash translated to consistent_hash on client_ip; client placement changes once at cutover (different hash function, full address instead of the IPv4 /24)", name)
		case "hash":
			if k := parseNginxHashKey(paramValues(o)); k.reason == "" {
				strategy = "consistent_hash"
				u.Hash = &config.HashConfig{Key: k.key, Name: k.name}
				t.report.note("upstream %s: hash translated to consistent_hash on %s; keys are re-placed once at cutover, keyless requests stay round-robin", name, k.key)
			} else {
				t.report.note("upstream %s: %s; using round_robin", name, k.reason)
			}
		case "random":
			t.report.note("upstream %s: %s balancing is not supported; using round_robin", name, o.GetName())
		case "keepalive", "keepalive_timeout", "keepalive_requests", "zone":
			// connection-pool tuning; safe to ignore
		default:
			t.report.skip(o, "unsupported upstream directive")
		}
	}
	if weighted && strategy == "round_robin" {
		strategy = "weighted_round_robin"
	}
	u.Strategy = strategy
	out.Upstreams = append(out.Upstreams, u)
	t.report.Upstreams++
}

// ----- directive-level helpers -------------------------------------------------

// parseListen extracts the listen address and whether the listener is TLS. It
// normalizes a bare port ("80") to ":80" and wildcard/IPv6-any forms to ":port",
// and returns an empty address for forms it cannot map (e.g. unix sockets).
func parseListen(params []string) (listen string, ssl bool) {
	for _, p := range params {
		if p == "ssl" {
			ssl = true
		}
	}
	if len(params) == 0 {
		return "", ssl
	}
	addr := params[0]
	switch {
	case addr == "ssl":
		return "", ssl
	case isAllDigits(addr):
		return ":" + addr, ssl
	case strings.HasPrefix(addr, "*:"):
		return ":" + addr[2:], ssl
	case strings.HasPrefix(addr, "[::]:"):
		return ":" + addr[len("[::]:"):], ssl
	case strings.HasPrefix(addr, "unix:"):
		return "", ssl
	default:
		return addr, ssl
	}
}

// hasListenToken reports whether a listen directive's parameters (beyond the
// address) contain the given token, case-insensitively.
func hasListenToken(params []string, token string) bool {
	if len(params) < 2 {
		return false
	}
	for _, p := range params[1:] {
		if strings.EqualFold(strings.TrimSpace(p), token) {
			return true
		}
	}
	return false
}

// matchConfig maps an nginx location modifier and path to a Jul.IA match. ok is
// false for forms that cannot be represented.
func matchConfig(mod, path string, rep *Report, line int) (config.MatchConfig, bool) {
	switch mod {
	case "=":
		return config.MatchConfig{Type: "exact", Path: path}, true
	case "~":
		return config.MatchConfig{Type: "regex", Path: path}, true
	case "~*":
		rep.note("location ~* %q at line %d: case-insensitive regex mapped to regex (case sensitivity not preserved)", path, line)
		return config.MatchConfig{Type: "regex", Path: path}, true
	case "^~":
		return config.MatchConfig{Type: "prefix", Path: path}, true
	case "":
		return config.MatchConfig{Type: "prefix", Path: path}, true
	default:
		rep.note("location modifier %q at line %d treated as a prefix match", mod, line)
		return config.MatchConfig{Type: "prefix", Path: path}, true
	}
}

// translateProxyPass normalizes an nginx proxy_pass value into a Jul.IA
// proxy_pass URL. A bare host gets an http:// scheme; an upstream name is kept
// verbatim so it resolves to the imported [[upstreams]] pool.
func isDirectUnixProxyPass(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	return strings.HasPrefix(v, "http://unix:") || strings.HasPrefix(v, "https://unix:")
}

// normalizeGRPCPassScheme rewrites an nginx grpc_pass target's scheme onto
// the http/https vocabulary Jul's native gRPC passthrough (loc.ProxyPass +
// loc.GRPC=true) actually dials: grpc:// becomes http:// (cleartext HTTP/2,
// h2c - nginx's own default scheme when grpc_pass omits one), grpcs://
// becomes https:// (HTTP/2 over TLS). A bare upstream/host name (no scheme)
// is returned unchanged, matching nginx's own grpc:// default and letting it
// resolve as a named upstream exactly like a schemeless proxy_pass value. Any
// other scheme (there are only two in nginx's grpc_pass vocabulary) is not
// recognized.
func normalizeGRPCPassScheme(v string) (rewritten string, recognized bool) {
	switch {
	case strings.HasPrefix(v, "grpcs://"):
		return "https://" + strings.TrimPrefix(v, "grpcs://"), true
	case strings.HasPrefix(v, "grpc://"):
		return "http://" + strings.TrimPrefix(v, "grpc://"), true
	case strings.Contains(v, "://"):
		return "", false
	default:
		return v, true
	}
}

func translateProxyPass(v string, rep *Report, line int) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return v
	}
	if !strings.Contains(v, "://") {
		v = "http://" + v
	}
	trimmed := strings.TrimRight(v, "/")
	if trimmed != v {
		rep.note("proxy_pass %q at line %d: trailing slash dropped; nginx rewrites the matched location prefix on a trailing-slash target, which Jul.IA does not — adjust the location/upstream path if needed", v, line)
	}
	if proxyPassHasURI(trimmed) {
		rep.note("proxy_pass %q at line %d: the target path is not a location-prefix replacement - Jul.IA's proxy always prepends it to the client's full incoming request path (net/http/httputil.ProxyRequest.SetURL semantics) rather than first stripping the matched location prefix as nginx does, so the backend-visible path differs whenever the location path does not exactly match the request", v, line)
	}
	return trimmed
}

// applyClientAuth resolves the bounded mTLS pairing collected from a server
// block's ssl_verify_client/ssl_client_certificate/ssl_crl directives. Jul's
// client_auth always requires a ca_file whenever its mode is not "none", so
// translation only proceeds when both a recognized mode and a CA bundle are
// present together; every other combination is reported and left untranslated
// rather than guessed.
func (t *translator) applyClientAuth(tls *config.TLSConfig, mode, caFile, crlFile string, line int) {
	if mode == "" || mode == "off" {
		return
	}
	var julMode string
	switch mode {
	case "on":
		julMode = "require"
	case "optional":
		julMode = "request"
	case "optional_no_ca":
		t.report.skipNamed("ssl_verify_client", line, "optional_no_ca accepts a client certificate without validating it against any CA; Jul's client_auth always validates against ca_file once enabled")
		return
	default:
		t.report.skipNamed("ssl_verify_client", line, "ssl_verify_client value is not recognized")
		return
	}
	if caFile == "" {
		t.report.skipNamed("ssl_verify_client", line, "ssl_verify_client "+mode+" requires a non-empty ssl_client_certificate; Jul's client_auth always requires a ca_file once enabled")
		return
	}
	tls.ClientAuth = &config.ClientAuthConfig{Mode: julMode, CAFile: caFile, CRLFile: crlFile}
}

// applyReturn maps an nginx `return` directive onto a location.
func applyReturn(loc *config.LocationConfig, params []string, rep *Report, line int) {
	if len(params) == 0 {
		return
	}
	code, err := strconv.Atoi(params[0])
	if err != nil {
		// `return <url>` is an implicit 302 redirect.
		loc.Return = 302
		loc.Redirect = params[0]
		return
	}
	loc.Return = code
	if len(params) >= 2 {
		arg := params[1]
		if code >= 300 && code < 400 {
			loc.Redirect = arg
		} else {
			rep.note("return %d at line %d: response text %q was dropped (no body field)", code, line, arg)
		}
	}
}

// applyRewrite maps an nginx `rewrite` directive onto a location.
func applyRewrite(loc *config.LocationConfig, params []string, rep *Report, line int) {
	if len(params) < 2 {
		rep.skipNamed("rewrite", line, "rewrite needs a pattern and a replacement")
		return
	}
	rw := config.RewriteConfig{Pattern: params[0], Replacement: params[1]}
	if len(params) >= 3 {
		switch params[2] {
		case "last", "break", "redirect", "permanent":
			rw.Flag = params[2]
		default:
			rep.note("rewrite flag %q at line %d was ignored", params[2], line)
		}
	}
	loc.Rewrites = append(loc.Rewrites, rw)
}

// minTLSFrom maps an nginx ssl_protocols list to a Jul.IA min_version. Legacy
// protocols raise the floor to 1.2 (with a note) since Jul.IA supports only 1.2
// and 1.3.
func minTLSFrom(params []string, rep *Report, line int) string {
	var has12, has13, hasLegacy bool
	for _, p := range params {
		switch p {
		case "TLSv1.2":
			has12 = true
		case "TLSv1.3":
			has13 = true
		case "TLSv1", "TLSv1.1", "SSLv3", "SSLv2":
			hasLegacy = true
		}
	}
	switch {
	case hasLegacy:
		rep.note("ssl_protocols at line %d lists legacy protocols; min_version set to 1.2", line)
		return "1.2"
	case has12:
		return "1.2"
	case has13:
		return "1.3"
	default:
		return ""
	}
}

// ----- tree helpers ------------------------------------------------------------

// serverSpec is an upstream backend extracted from a `server` directive.
type serverSpec struct {
	addr           string
	weight         int
	down           bool
	backup         bool
	line           int
	maxFails       int
	hasMaxFails    bool
	failTimeout    config.Duration
	hasFailTimeout bool
}

// allSameInt reports whether every element of vs is equal (vacuously true for
// zero or one element).
func allSameInt(vs []int) bool {
	if len(vs) == 0 {
		return true
	}
	for _, v := range vs[1:] {
		if v != vs[0] {
			return false
		}
	}
	return true
}

// allSameDuration reports whether every element of vs is equal (vacuously
// true for zero or one element).
func allSameDuration(vs []config.Duration) bool {
	if len(vs) == 0 {
		return true
	}
	for _, v := range vs[1:] {
		if v != vs[0] {
			return false
		}
	}
	return true
}

// topLevelDirectives returns the directives at the root of the configuration.
func topLevelDirectives(src *ngx.Config) []ngx.IDirective {
	if src == nil {
		return nil
	}
	return src.GetDirectives()
}

// paramValues returns a directive's parameters as plain strings.
func paramValues(d ngx.IDirective) []string {
	ps := d.GetParameters()
	out := make([]string, 0, len(ps))
	for i := range ps {
		out = append(out, ps[i].Value)
	}
	return out
}

// children returns the directives inside a directive's block, or nil when it has
// no block.
func children(d ngx.IDirective) []ngx.IDirective {
	b := d.GetBlock()
	if b == nil {
		return nil
	}
	return b.GetDirectives()
}

// httpChildren returns the directives inside an http block, handling both the
// typed *HTTP wrapper (which holds servers separately) and a raw directive.
func httpChildren(d ngx.IDirective) []ngx.IDirective {
	if h, ok := d.(*ngx.HTTP); ok {
		out := make([]ngx.IDirective, 0, len(h.Servers)+len(h.Directives))
		for _, s := range h.Servers {
			out = append(out, s)
		}
		out = append(out, h.Directives...)
		return out
	}
	return children(d)
}

// locationModifierAndPath returns the modifier and match path of a location,
// handling both the typed *Location wrapper and a raw directive.
func locationModifierAndPath(d ngx.IDirective) (mod, path string, ok bool) {
	if loc, is := d.(*ngx.Location); is && loc.Match != "" {
		return loc.Modifier, loc.Match, true
	}
	ps := paramValues(d)
	switch len(ps) {
	case 0:
		return "", "", false
	case 1:
		return "", ps[0], true
	default:
		return ps[0], ps[1], true
	}
}

// upstreamFrom extracts the name, backend servers, and remaining directives of
// an upstream block, handling both the typed *Upstream wrapper and a raw
// directive.
func upstreamFrom(d ngx.IDirective) (name string, servers []serverSpec, others []ngx.IDirective) {
	if up, ok := d.(*ngx.Upstream); ok {
		name = up.UpstreamName
		for _, us := range up.UpstreamServers {
			servers = append(servers, serverSpecFromTyped(us))
		}
		return name, servers, up.Directives
	}
	ps := paramValues(d)
	if len(ps) > 0 {
		name = ps[0]
	}
	for _, c := range children(d) {
		if c.GetName() == "server" {
			servers = append(servers, serverSpecFromParams(paramValues(c), c.GetLine()))
		} else {
			others = append(others, c)
		}
	}
	return name, servers, others
}

func serverSpecFromTyped(us *ngx.UpstreamServer) serverSpec {
	s := serverSpec{addr: us.Address, line: us.GetLine()}
	if w, ok := us.Parameters["weight"]; ok {
		s.weight = atoiSafe(w)
	}
	if mf, ok := us.Parameters["max_fails"]; ok {
		if n, err := strconv.Atoi(strings.TrimSpace(mf)); err == nil && n >= 0 {
			s.maxFails, s.hasMaxFails = n, true
		}
	}
	if ft, ok := us.Parameters["fail_timeout"]; ok {
		if d, ok := parseNginxDuration(ft); ok {
			s.failTimeout, s.hasFailTimeout = d, true
		}
	}
	for _, f := range us.Flags {
		switch f {
		case "down":
			s.down = true
		case "backup":
			s.backup = true
		}
	}
	return s
}

func serverSpecFromParams(ps []string, line int) serverSpec {
	s := serverSpec{line: line}
	if len(ps) > 0 {
		s.addr = ps[0]
	}
	for _, p := range ps[1:] {
		switch {
		case strings.HasPrefix(p, "weight="):
			s.weight = atoiSafe(strings.TrimPrefix(p, "weight="))
		case p == "down":
			s.down = true
		case p == "backup":
			s.backup = true
		case strings.HasPrefix(p, "max_fails="):
			if n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(p, "max_fails="))); err == nil && n >= 0 {
				s.maxFails, s.hasMaxFails = n, true
			}
		case strings.HasPrefix(p, "fail_timeout="):
			if d, ok := parseNginxDuration(strings.TrimPrefix(p, "fail_timeout=")); ok {
				s.failTimeout, s.hasFailTimeout = d, true
			}
		}
	}
	return s
}

// hasRootPathLocation reports whether any location already matches "/".
func hasRootPathLocation(locs []config.LocationConfig) bool {
	for _, l := range locs {
		if l.Match.Path == "/" {
			return true
		}
	}
	return false
}

// processLevelDirectives are top-level nginx directives that configure the
// nginx process itself and have no per-server Jul.IA equivalent; they are
// ignored without a report entry to keep the output focused on real gaps.
var processLevelDirectives = map[string]bool{
	"events": true, "worker_processes": true, "worker_rlimit_nofile": true,
	"pid": true, "user": true, "daemon": true, "master_process": true,
	"load_module": true, "pcre_jit": true, "error_log": true,
}

func isIgnorableProcessDirective(name string) bool { return processLevelDirectives[name] }

func isOn(params []string) bool {
	return len(params) > 0 && strings.EqualFold(params[0], "on")
}

func atoiSafe(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0
	}
	return n
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
