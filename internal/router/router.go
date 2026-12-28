// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package router

import (
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"jul/internal/agenttraffic"
	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/respwriter"
	"jul/internal/websocketx"
)

// Builder constructs the http.Handler for a location's action. The router seeds
// built-in Builders for the config-only actions (deny, redirect, return); the
// caller (the composition root in main) supplies the content actions (static,
// proxy, fastcgi) and may register or override others. This single registry is
// the seam future action types — plugin, graphql, AI gateway, webtransport —
// plug into: add a LocationConfig field, an actionOf case, and a Builder here,
// with no change to the router's dispatch core. Cross-cutting concerns (auth,
// rate limiting, guardrails) stay LocationModifiers that compose around the
// action; they are never actions themselves.
type Builder func(srv config.ServerConfig, loc config.LocationConfig) (http.Handler, error)

type locationRoute struct {
	matchType string
	path      string
	re        *regexp.Regexp
	// predicates is the location's compiled method/header/query predicate set,
	// or nil when it constrains nothing beyond its path (ADR 0018 §2-§5).
	predicates          *compiledPredicates
	rewrites            []compiledRewrite
	withdrawn           http.Handler
	handler             http.Handler
	metricRoute         string
	routeID             string
	sendTimeout         time.Duration
	overrideSendTimeout bool
	hasPlugins          bool
	namedPacingMethods  []string
	namedDownloadPost   string
	// index is the location's position in its server block's declaration order,
	// which is the only tie-breaker in selection and the coordinate the typed
	// patch API and the route-test surface address a location by.
	index int
}

type serverRoute struct {
	names      []string
	metricHost string
	locations  []*locationRoute
	// The four selection tiers, precomputed so no ordering decision is made per
	// request: exact in declaration order (indexed by path once the tier grows
	// past exactMapThreshold), regex and root in declaration order, non-root
	// prefixes by descending path length with ties in declaration order
	// (ADR 0018 §6).
	exactLocations       []*locationRoute
	exactByPath          map[string][]*locationRoute
	prefixLocations      []*locationRoute
	regexLocations       []*locationRoute
	rootLocations        []*locationRoute
	redirectHTTPS        int // status code (301/308) to redirect HTTP->HTTPS, or 0
	sendTimeout          time.Duration
	writeTimeout         time.Duration
	hasPlugins           bool
	hasNamedDownloadPost bool
	preserveAgentTarget  bool
	// index is the server block's position in config.Config.Servers, so a
	// selection can be reported back in the operator's own coordinates.
	index int
}

func (s *serverRoute) score(host string) int { return normalizedHostScore(s.names, host) }

type addrRouter struct {
	servers []*serverRoute
	def     *serverRoute // default server for this address (first declared)
}

// match selects the server block for a host, falling back to the default
// server when no server_name matches. The boolean reports whether the winning
// server matched by server_name (score > 0) rather than by default fallback.
func (ar *addrRouter) match(host string) (*serverRoute, bool) {
	h := normalizeHost(host)
	best := ar.def
	bestScore := 0
	for _, s := range ar.servers {
		if sc := s.score(h); sc > bestScore {
			bestScore = sc
			best = s
		}
	}
	return best, bestScore > 0
}

// Router holds the compiled routing tables, keyed by listen address.
type Router struct {
	byAddr map[string]*addrRouter
	log    *slog.Logger
}

// LocationModifier returns optional middleware to wrap a location's handler,
// derived from the server and location config. A nil result adds no middleware.
// It is the per-location extension point for cross-cutting concerns such as
// rate limiting (and later authentication), applied as the outermost wrapper.
type LocationModifier func(config.ServerConfig, config.LocationConfig) middleware.Middleware

// IndexedLocationModifier also identifies the declaration that owns the middleware.
type IndexedLocationModifier func(int, int, config.ServerConfig, config.LocationConfig) middleware.Middleware

// New compiles a Router from cfg. The router provides built-in builders for the
// config-only actions (deny, redirect, return); builders supplies the content
// actions (static, proxy, fastcgi) and may register or override others. fallback
// handles an action with no registered builder (it lets earlier build phases run
// before every handler exists). locModifier, when non-nil, may wrap each
// location's handler with additional middleware.
func New(cfg *config.Config, builders map[string]Builder, fallback Builder, locModifier LocationModifier, log *slog.Logger) (*Router, error) {
	var indexed IndexedLocationModifier
	if locModifier != nil {
		indexed = func(_, _ int, srv config.ServerConfig, loc config.LocationConfig) middleware.Middleware {
			return locModifier(srv, loc)
		}
	}
	return NewIndexed(cfg, builders, fallback, indexed, log)
}

// NewIndexed compiles a router with declaration-indexed location middleware.
func NewIndexed(cfg *config.Config, builders map[string]Builder, fallback Builder, locModifier IndexedLocationModifier, log *slog.Logger) (*Router, error) {
	if fallback == nil {
		fallback = notImplementedBuilder
	}
	// Seed the registry with the router's built-in action builders, then overlay
	// the caller's builders so every action dispatches through one uniform lookup
	// in buildServerRoute. Caller-supplied builders override a built-in of the
	// same action name.
	reg := builtinBuilders()
	for action, b := range builders {
		reg[action] = b
	}
	r := &Router{byAddr: map[string]*addrRouter{}, log: log}

	for i, srv := range cfg.Servers {
		if srv.Listen == "" {
			continue
		}
		srv.MIME = config.ResolveMIME(cfg.MIME, srv.MIME)
		sr, err := buildServerRoute(i, srv, reg, fallback, locModifier, cfg, log)
		if err != nil {
			return nil, err
		}
		sr.index = i
		ar := r.byAddr[srv.Listen]
		if ar == nil {
			ar = &addrRouter{}
			r.byAddr[srv.Listen] = ar
		}
		if ar.def != nil {
			sr.writeTimeout = ar.def.writeTimeout
		}
		ar.servers = append(ar.servers, sr)
		if ar.def == nil {
			ar.def = sr
		}
	}
	return r, nil
}

func buildServerRoute(serverIndex int, srv config.ServerConfig, reg map[string]Builder, fallback Builder, locModifier IndexedLocationModifier, cfg *config.Config, log *slog.Logger) (*serverRoute, error) {
	downloadGETAdmission := cfg.DownloadPacing != nil && cfg.DownloadPacing.Enabled
	var metricHost string
	if len(srv.ServerNames) > 0 {
		metricHost = normalizeHost(srv.ServerNames[0])
	}
	sr := &serverRoute{
		names:         normalizeServerNames(srv.ServerNames),
		metricHost:    metricHost,
		redirectHTTPS: srv.RedirectHTTPS,
		sendTimeout:   srv.SendTimeout.Std(),
		writeTimeout:  srv.WriteTimeout.Std(),
		hasPlugins:    len(srv.Plugins) > 0,
	}

	bodyLimit := srv.ClientMaxBodySize.Bytes()
	for i, loc := range srv.Locations {
		sr.preserveAgentTarget = sr.preserveAgentTarget || loc.AgentTraffic != ""
		loc.MIME = config.ResolveMIME(srv.MIME, loc.MIME)
		lr := &locationRoute{
			matchType: loc.Match.Type, path: loc.Match.Path, index: i,
			hasPlugins: len(loc.Plugins) > 0 || loc.Plugin != "",
		}
		if !loc.Withdrawn {
			methods := config.NamedPacingMethods(cfg, loc)
			lr.namedPacingMethods = methods
			if downloadGETAdmission && loc.DownloadPacingSubpool != "" && len(methods) == 1 && methods[0] == http.MethodPost {
				lr.namedDownloadPost = loc.DownloadPacingSubpool
				sr.hasNamedDownloadPost = true
			}
		}
		lr.metricRoute = "_unidentified"
		if loc.RouteID != nil && *loc.RouteID != "" {
			lr.metricRoute = *loc.RouteID
			if !config.ContainsSecretRef(*loc.RouteID) {
				lr.routeID = *loc.RouteID
			}
		}
		if loc.SendTimeout != nil {
			lr.sendTimeout = loc.SendTimeout.Std()
			lr.overrideSendTimeout = true
		}

		if loc.Match.Type == "regex" {
			re, err := regexp.Compile(loc.Match.Path)
			if err != nil {
				return nil, fmt.Errorf("location regex %q: %w", loc.Match.Path, err)
			}
			lr.re = re
		}

		// Predicates compile here, inside Prepare, so an invalid one fails the
		// reload transaction before Publish and can never partially activate.
		predicates, err := compilePredicates(loc)
		if err != nil {
			return nil, err
		}
		lr.predicates = predicates

		rewrites, err := compileRewrites(loc.Rewrites)
		if err != nil {
			return nil, err
		}
		lr.rewrites = rewrites
		if loc.Withdrawn {
			lr.withdrawn = buildWithdrawnHandler(loc.ResponseHeaders)
		}

		action, err := actionOf(loc)
		if err != nil {
			return nil, err
		}

		// Every action — built-in, content, or future plugin — is constructed
		// through the one registry lookup, falling back when no builder is set.
		b := reg[action]
		if b == nil {
			b = fallback
		}
		h, err := b(srv, loc)
		if err != nil {
			return nil, err
		}
		var bodyLimitRejected http.HandlerFunc
		if loc.GRPC {
			if observer, ok := h.(interface {
				ObserveBodyLimit(http.ResponseWriter, *http.Request)
			}); ok {
				bodyLimitRejected = observer.ObserveBodyLimit
			}
		}
		if action != ActionProxy {
			next := h
			h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if websocketx.IsExtendedRequest(r) {
					http.Error(w, "WebSocket Extended CONNECT requires a proxy route", http.StatusNotImplemented)
					return
				}
				next.ServeHTTP(w, r)
			})
		}

		// Per-location body limit (location override wins over server default).
		limit := bodyLimit
		if loc.ClientMaxBodySize > 0 {
			limit = loc.ClientMaxBodySize.Bytes()
		}
		if downloadGETAdmission && action == ActionStatic && DownloadPacingEligible(loc, action) {
			static := h
			h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if middleware.AdmitDownloadDeliveryGET(w, r) {
					static.ServeHTTP(w, r)
				}
			})
		}
		h = middleware.BodyLimitWithRejection(limit, bodyLimitRejected)(h)
		if lr.namedDownloadPost != "" {
			next := h
			h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, ok := middleware.PacingPreBodyAdmission(w, r); ok {
					next.ServeHTTP(w, r)
				}
			})
		}

		// Per-location modifier (e.g. rate limiting) wraps outside BodyLimit so it
		// runs before the request body is read.
		if locModifier != nil {
			if mw := locModifier(serverIndex, i, srv, loc); mw != nil {
				h = mw(h)
			}
		}

		// The response policy (response_headers + CORS) is the outermost
		// per-location wrapper (ADR 0018 §10), so it decorates every response the
		// location can produce: auth 401, rate-limit 429, WAF 403, BodyLimit 413,
		// upstream 502, cache hit, static 404, redirect. The location-scoped
		// recover sits immediately inside it, so a panic after route selection
		// produces a 500 carrying the location's policy headers instead of an
		// opaque one from the global recover outside the router. A location with
		// neither response_headers nor cors installs no wrapper.
		if rp := middleware.ResponsePolicyWithExpires(loc.ResponseHeaders, middleware.CompileCORS(loc.CORS), loc.Expires); rp != nil {
			h = rp(middleware.Recover(log)(h))
		}

		lr.handler = h
		sr.locations = append(sr.locations, lr)
	}
	sr.indexLocations()
	return sr, nil
}

// exactMapThreshold is the number of exact locations above which tier-1
// switches from a flat slice scan to a path-keyed map lookup. For 0–4 exact
// routes a contiguous slice comparison (len+memcmp) beats runtime.mapaccess1_faststr;
// above that, O(1) map lookup prevents large exact tables from slowing down
// every request that falls through to prefix/regex/root tiers.
const exactMapThreshold = 4

// indexLocations derives the selection tiers from the declaration-ordered
// location list. It runs once per handler generation, so no ordering decision is
// ever made per request (ADR 0018 §6).
func (s *serverRoute) indexLocations() {
	s.exactLocations, s.exactByPath = nil, nil
	s.prefixLocations = nil
	s.regexLocations, s.rootLocations = nil, nil
	for _, lr := range s.locations {
		switch {
		case lr.matchType == "exact":
			s.exactLocations = append(s.exactLocations, lr)
		case lr.matchType == "regex":
			s.regexLocations = append(s.regexLocations, lr)
		case lr.path == "/":
			s.rootLocations = append(s.rootLocations, lr)
		default:
			s.prefixLocations = append(s.prefixLocations, lr)
		}
	}
	if len(s.exactLocations) > exactMapThreshold {
		s.exactByPath = make(map[string][]*locationRoute, len(s.exactLocations))
		for _, lr := range s.exactLocations {
			s.exactByPath[lr.path] = append(s.exactByPath[lr.path], lr)
		}
	}
	// Longest prefix first, ties in declaration order. SliceStable is what makes
	// the tie-break a property of the table rather than of the sort.
	sort.SliceStable(s.prefixLocations, func(i, j int) bool {
		return len(s.prefixLocations[i].path) > len(s.prefixLocations[j].path)
	})
}

func compileRewrites(rules []config.RewriteConfig) ([]compiledRewrite, error) {
	out := make([]compiledRewrite, 0, len(rules))
	for _, rule := range rules {
		re, err := regexp.Compile(rule.Pattern)
		if err != nil {
			return nil, fmt.Errorf("rewrite pattern %q: %w", rule.Pattern, err)
		}
		out = append(out, compiledRewrite{re: re, replacement: rule.Replacement, flag: rule.Flag})
	}
	return out, nil
}

// For returns the http.Handler serving a given listen address.
func (r *Router) For(addr string) http.Handler {
	return r.forListener(addr, false)
}

func (r *Router) forListener(addr string, requirePreselection bool) http.Handler {
	ar := r.byAddr[addr]
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var selection *preselection
		if requirePreselection {
			if !r.preselectionValid(addr, req) {
				http.Error(w, "routing inputs changed after preselection", http.StatusServiceUnavailable)
				return
			}
			selection, _ = req.Context().Value(preselectionKey{}).(*preselection)
		}
		if req.Method == http.MethodConnect {
			protocol, extended := websocketx.ExtendedProtocol(req)
			if !extended {
				http.Error(w, "CONNECT is not supported", http.StatusBadRequest)
				return
			}
			if !strings.EqualFold(protocol, "websocket") {
				http.Error(w, "extended CONNECT protocol is not supported", http.StatusNotImplemented)
				return
			}
			if !websocketx.ValidExtendedRequest(req) {
				http.Error(w, "invalid WebSocket Extended CONNECT handshake", http.StatusBadRequest)
				return
			}
			req = websocketx.AsApplicationRequest(req)
		}
		if ar == nil {
			http.NotFound(w, req)
			return
		}
		var srv *serverRoute
		var matchedHost bool
		if selection == nil {
			srv, matchedHost = ar.match(req.Host)
		} else {
			srv, matchedHost = selection.server, selection.matchedHost
		}
		if srv == nil {
			http.NotFound(w, req)
			return
		}
		metricHost := "_other"
		if matchedHost && len(srv.names) > 0 {
			metricHost = srv.metricHost
		}
		middleware.SetHTTPMetricLabels(req, metricHost, "_unmatched")
		var absoluteDeadline time.Time
		if srv.writeTimeout > 0 {
			absoluteDeadline = time.Now().Add(srv.writeTimeout)
		}
		if srv.redirectHTTPS != 0 && req.TLS == nil {
			w = respwriter.WithRequestSendTimeout(w, req, srv.sendTimeout, absoluteDeadline)
			if srv.sendTimeout > 0 {
				defer respwriter.FinishRequestSendTimeout(w, req, srv.sendTimeout, absoluteDeadline)
			}
			redirectToHTTPS(w, req, srv.redirectHTTPS)
			return
		}
		if srv.preserveAgentTarget {
			req = agenttraffic.PreserveTarget(req)
		}
		canonicalizeRequest(req)
		var loc *locationRoute
		if selection == nil {
			loc = srv.selectLocation(req)
		} else {
			loc = selection.location
		}
		refuseHead := false
		if loc == nil {
			loc = srv.headPacingRefusal(req, req.URL.Path, nil)
			refuseHead = loc != nil
		}
		if loc == nil {
			w = respwriter.WithRequestSendTimeout(w, req, srv.sendTimeout, absoluteDeadline)
			if srv.sendTimeout > 0 {
				defer respwriter.FinishRequestSendTimeout(w, req, srv.sendTimeout, absoluteDeadline)
			}
			http.NotFound(w, req)
			return
		}
		middleware.SetHTTPMetricLabels(req, metricHost, loc.metricRoute)
		middleware.RecordServingRoute(req.Context(), loc.routeID, srv.index, loc.index)
		sendTimeout := srv.sendTimeout
		if loc.overrideSendTimeout {
			sendTimeout = loc.sendTimeout
		}
		w = respwriter.WithRequestSendTimeout(w, req, sendTimeout, absoluteDeadline)
		if sendTimeout > 0 {
			defer respwriter.FinishRequestSendTimeout(w, req, sendTimeout, absoluteDeadline)
		}
		if loc.withdrawn != nil {
			loc.withdrawn.ServeHTTP(w, req)
			return
		}
		if reg, genID := respwriter.ExchangeRegistryFrom(req.Context()); reg != nil {
			var releaseEx func()
			w, req, _, releaseEx = reg.Admit(w, req, respwriter.EntryCoord{
				GenID:         genID,
				ListenAddr:    addr,
				ServerIndex:   srv.index,
				LocationIndex: loc.index,
				RouteID:       loc.routeID,
			})
			defer releaseEx()
		}
		if refuseHead {
			ctx := middleware.WithPacingPreBodyRefusal(req.Context(), func(w http.ResponseWriter, req *http.Request) int {
				middleware.RefuseNamedPacingRequest(w, req, r.log, http.StatusMethodNotAllowed, "download", loc.namedDownloadPost, http.MethodPost, nil)
				return http.StatusMethodNotAllowed
			})
			req = req.WithContext(ctx)
		}
		if len(loc.rewrites) > 0 {
			clientPath := req.URL.Path
			if applyRewrites(loc.rewrites, w, req) {
				return
			}
			if req.URL.Path != clientPath {
				req = middleware.WithClientPath(req, clientPath)
			}
		}
		loc.handler.ServeHTTP(w, req)
	})
}

// notImplementedBuilder is the default fallback: it returns a handler that
// reports the action is not yet wired up. Replaced as later phases register
// real builders.
func notImplementedBuilder(_ config.ServerConfig, loc config.LocationConfig) (http.Handler, error) {
	action, _ := actionOf(loc)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotImplemented)
		fmt.Fprintf(w, "501 action %q not implemented yet (path %s)\n", action, loc.Match.Path)
	}), nil
}
