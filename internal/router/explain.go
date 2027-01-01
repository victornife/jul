// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package router

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"

	"jul/internal/config"
	"jul/internal/websocketx"
)

// This file exposes the router's own selection to the diagnostic surfaces.
//
// ADR 0014 allows exactly one server-side implementation behind every operator
// surface, and ADR 0018 §14 applies it here by name: the admin route-test
// endpoint used to carry its own bestServer/bestLocation pair, which was merely
// stale before predicates existed and would have become a second matching
// *semantics* the moment they did. Explain is the seam that removes it — the
// same tier slices, the same enumeration, the same predicates.

// RouteCandidate is one location the enumeration visited, in visit order.
type RouteCandidate struct {
	// ServerIndex and LocationIndex are coordinates into the operator's own
	// configuration: config.Config.Servers[ServerIndex].Locations[LocationIndex].
	ServerIndex   int
	LocationIndex int
	// Tier is 1 for exact, 2 for prefix, 3 for regex and 4 for the `prefix "/"`
	// catch-all.
	Tier      int
	MatchType string
	Path      string
	// Selected is true for the one candidate that took the request.
	Selected bool
	// Rejection names the predicate that rejected this candidate — for example
	// "match.methods" or "match.headers[1]" — and is empty on the selected one.
	// A predicate mismatch is never logged per request, so this is the only
	// place an operator can see one.
	Rejection string
}

// Explanation is the full result of resolving a request against the compiled
// table: which server block took the host, every path candidate it produced,
// and which of them survived its predicates.
type Explanation struct {
	// ServerMatched reports whether any server block was selected for the host.
	ServerMatched bool
	// ServerIndex is the index into config.Config.Servers of the selected block.
	ServerIndex int
	// Candidates is every visited candidate, in enumeration order. Enumeration
	// stops at the selected candidate, so a candidate declared after it does not
	// appear: it was never consulted, which is itself the answer to "why not
	// this route".
	Candidates []RouteCandidate
	// Selected indexes Candidates, or is -1 when no application route matched.
	Selected int
	// PacingRefusal identifies a policy-only location for a method excluded by
	// named pacing, either on a normal match or after a HEAD miss.
	// RefusalCandidates records the POST lookup separately from normal routing.
	PacingRefusal     *RouteCandidate
	PacingAllow       string
	RefusalCandidates []RouteCandidate
	// RewriteRedirect reports a redirecting rewrite before the location action,
	// unless a listener redirect or withdrawal gate takes precedence.
	RewriteRedirect bool
	// RewrittenPath is the path a non-redirecting rewrite hands the location
	// action, or "" when no rewrite changes the path.
	RewrittenPath string
}

// SelectedCandidate returns the winning candidate, if any.
func (e Explanation) SelectedCandidate() (RouteCandidate, bool) {
	if e.Selected < 0 || e.Selected >= len(e.Candidates) {
		return RouteCandidate{}, false
	}
	return e.Candidates[e.Selected], true
}

// Explain resolves req the way For does and reports every step, without running
// a handler, dialling an upstream or mutating anything. host is the value the
// request's Host header would carry.
//
// Server selection differs from For in one respect and one only: For is scoped
// to the listen address the connection arrived on, whereas a dry run has no
// connection, so every configured block is considered and a block with no
// server_names acts as the default. Location selection is identical code.
func (r *Router) Explain(host string, req *http.Request) Explanation {
	return explainServer(r.bestServerForHost(host), req)
}

// ExplainListener resolves req exactly as For(addr) would. Server selection is
// scoped to the listen address, so a block on another address is never
// considered. An address with no compiled server matches nothing.
func (r *Router) ExplainListener(addr, host string, req *http.Request) Explanation {
	ar := r.byAddr[addr]
	if ar == nil {
		return Explanation{Selected: -1}
	}
	srv, _ := ar.match(host)
	return explainServer(srv, req)
}

// SelectListener reports declaration coordinates for an ordinary HTTP request
// without tracing rejected candidates, applying rewrites, or mutating req.
// A missing server or application location has index -1. policyOnly denotes
// the HEAD fallback that would run pacing policy without an application match.
func (r *Router) SelectListener(addr string, req *http.Request) (serverIndex, locationIndex int, policyOnly bool) {
	ar := r.byAddr[addr]
	if ar == nil {
		return -1, -1, false
	}
	srv, _ := ar.match(req.Host)
	if srv == nil {
		return -1, -1, false
	}
	if srv.redirectHTTPS != 0 && req.TLS == nil {
		return srv.index, -1, false
	}
	request := *req
	u := *req.URL
	request.URL = &u
	canonicalizeRequest(&request)
	if loc := srv.selectLocation(&request); loc != nil {
		return srv.index, loc.index, false
	}
	return srv.index, -1, srv.headPacingRefusal(&request, u.Path, nil) != nil
}

// ListenersForHost returns, sorted, every listen address that would accept a
// request for host, by server_name or as the address's default server.
func (r *Router) ListenersForHost(host string) []string {
	return r.listenersForHost(host, false)
}

// NamedListenersForHost excludes default matches on other listeners, but does
// not choose between multiple addresses that explicitly accept a name.
func (r *Router) NamedListenersForHost(host string) []string {
	return r.listenersForHost(host, true)
}

func (r *Router) listenersForHost(host string, requireName bool) []string {
	var out []string
	for addr, ar := range r.byAddr {
		if srv, named := ar.match(host); srv != nil && (!requireName || named) {
			out = append(out, addr)
		}
	}
	sort.Strings(out)
	return out
}

func explainServer(srv *serverRoute, req *http.Request) Explanation {
	out := Explanation{Selected: -1}
	if srv == nil {
		return out
	}
	out.ServerMatched = true
	out.ServerIndex = srv.index

	path := canonicalPath(req.URL.Path)
	makeCandidate := func(tier int, loc *locationRoute) RouteCandidate {
		return RouteCandidate{
			ServerIndex:   srv.index,
			LocationIndex: loc.index,
			Tier:          tier,
			MatchType:     normalizedMatchType(loc.matchType),
			Path:          loc.path,
		}
	}
	recordRewrite := func(loc *locationRoute) {
		if loc.withdrawn == nil && (srv.redirectHTTPS == 0 || req.TLS != nil) {
			to, _, status := evaluateRewrites(loc.rewrites, path)
			out.RewriteRedirect = status != 0
			if status == 0 && to != path {
				out.RewrittenPath = to
			}
		}
	}
	q := requestQuery{raw: req.URL.RawQuery}
	srv.eachCandidate(path, func(tier int, loc *locationRoute) bool {
		candidate := makeCandidate(tier, loc)
		ok, failure := loc.predicates.match(req, &q)
		if ok {
			candidate.Selected = true
			out.Candidates = append(out.Candidates, candidate)
			out.Selected = len(out.Candidates) - 1
			recordRewrite(loc)
			if loc.namedPacingMethods != nil && !slices.Contains(loc.namedPacingMethods, req.Method) &&
				(srv.redirectHTTPS == 0 || req.TLS != nil) {
				out.PacingRefusal = &out.Candidates[out.Selected]
				out.PacingAllow = strings.Join(loc.namedPacingMethods, ", ")
			}
			return true
		}
		candidate.Rejection = failure.field()
		out.Candidates = append(out.Candidates, candidate)
		return false
	})
	if out.Selected == -1 && (srv.redirectHTTPS == 0 || req.TLS != nil) {
		refused := srv.headPacingRefusal(req, path, func(tier int, loc *locationRoute, ok bool, failure predicateFailure) {
			candidate := makeCandidate(tier, loc)
			candidate.Selected, candidate.Rejection = ok, failure.field()
			out.RefusalCandidates = append(out.RefusalCandidates, candidate)
		})
		if refused != nil {
			out.PacingRefusal = &out.RefusalCandidates[len(out.RefusalCandidates)-1]
			out.PacingAllow = http.MethodPost
			recordRewrite(refused)
		}
	}
	return out
}

// bestServerForHost picks the block a dry-run request resolves to: the highest
// host score wins, a block without server_names acts as the default, and ties go
// to the first declared block.
//
// byAddr is a map, so the traversal order is undefined — which is why the
// tie-break is the block's declaration index rather than "the first one seen".
// The result is identical for every iteration order.
func (r *Router) bestServerForHost(host string) *serverRoute {
	h := normalizeHost(host)
	var best *serverRoute
	bestScore := 0
	for _, ar := range r.byAddr {
		for _, srv := range ar.servers {
			score := srv.score(h)
			if score == 0 && len(srv.names) == 0 {
				score = 1 // the default server for its address
			}
			if score == 0 {
				continue
			}
			if best == nil || score > bestScore || (score == bestScore && srv.index < best.index) {
				best, bestScore = srv, score
			}
		}
	}
	return best
}

// field renders the failure as the configuration path of the predicate that
// rejected the candidate.
func (f predicateFailure) field() string {
	switch f.kind {
	case "method":
		return "match.methods"
	case "header":
		return fmt.Sprintf("match.headers[%d]", f.index)
	case "query":
		return fmt.Sprintf("match.query[%d]", f.index)
	default:
		return ""
	}
}

// normalizedMatchType renders an omitted match type as the documented default.
func normalizedMatchType(t string) string {
	if t == "" {
		return "prefix"
	}
	return t
}

// PathCandidateIndices returns the declaration indices of locations in srv whose
// path matches rawPath under the router's four-tier precedence order (ADR 0018
// §6), stopping at the first matching location that has no request predicates.
// It returns ok = false when any regex location in srv fails to compile.
func PathCandidateIndices(srv config.ServerConfig, rawPath string) (indices []int, ok bool) {
	sr := &serverRoute{}
	for i, loc := range srv.Locations {
		lr := &locationRoute{matchType: loc.Match.Type, path: loc.Match.Path, index: i}
		if loc.Match.Type == "regex" {
			re, err := regexp.Compile(loc.Match.Path)
			if err != nil {
				return nil, false
			}
			lr.re = re
		}
		sr.locations = append(sr.locations, lr)
	}
	sr.indexLocations()
	sr.eachCandidate(canonicalPath(rawPath), func(_ int, loc *locationRoute) bool {
		indices = append(indices, loc.index)
		return !srv.Locations[loc.index].Match.HasPredicates()
	})
	return indices, true
}

// Select reports the server and location declaration indexes that For(addr)
// routes req to, or false when it answers with a redirect or 404. Unlike
// Explain it is scoped to the listen address. It does not mutate req.
func (r *Router) Select(addr string, req *http.Request) (server, location int, ok bool) {
	ar := r.byAddr[addr]
	if ar == nil || req.URL == nil {
		return 0, 0, false
	}
	if req.Method == http.MethodConnect {
		if !websocketx.ValidExtendedRequest(req) {
			return 0, 0, false
		}
		req = websocketx.AsApplicationRequest(req)
	}
	srv, _ := ar.match(req.Host)
	if srv == nil || (srv.redirectHTTPS != 0 && req.TLS == nil) {
		return 0, 0, false
	}
	clone := *req
	u := *req.URL
	clone.URL = &u
	canonicalizeRequest(&clone)
	loc := srv.selectLocation(&clone)
	if loc == nil {
		return 0, 0, false
	}
	return srv.index, loc.index, true
}
