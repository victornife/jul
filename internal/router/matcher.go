// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package router

import (
	"net/http"
	"regexp"
	"strings"

	"jul/internal/config"
	"jul/internal/respwriter"
)

// LocationMayCompete reports whether competitor can win for a request that
// also matches target. Regex intersections are conservatively assumed.
func LocationMayCompete(target, competitor config.MatchConfig) bool {
	if target.Type == "exact" {
		return competitor.Type == "exact" && target.Path == competitor.Path
	}
	if target.Type == "regex" {
		return competitor.Type == "exact" || competitor.Type == "regex" || competitor.Path != "/"
	}
	if target.Path == "/" {
		return competitor.Type == "regex" || competitor.Path == "" || strings.HasPrefix(competitor.Path, "/")
	}
	return competitor.Type != "regex" && strings.HasPrefix(competitor.Path, target.Path)
}

// LocationDeclarationOrderGroup groups matchers whose declaration order can
// affect selection. All regexes share one group because they may overlap.
func LocationDeclarationOrderGroup(match config.MatchConfig) string {
	switch match.Type {
	case "regex":
		return "regex"
	case "exact":
		return "exact\x00" + match.Path
	default:
		return "prefix\x00" + match.Path
	}
}

// compiledRewrite is a regex rewrite rule prepared at build time.
type compiledRewrite struct {
	re          *regexp.Regexp
	replacement string
	flag        string // "", "last", "break", "redirect", "permanent"
}

// applyRewrites runs the location's rewrite rules against the request path.
// It returns true if it already wrote a response (a redirect), in which case
// the caller must not continue to the handler.
//
// Simplification vs NGINX: "last" and "break" both stop further rewriting but
// do not trigger a fresh location search; the already-matched location handles
// the (rewritten) request.
func applyRewrites(rules []compiledRewrite, w http.ResponseWriter, r *http.Request) bool {
	path, target, status := evaluateRewrites(rules, r.URL.Path)
	r.URL.Path = path
	if status != 0 {
		respwriter.Redirect(w, r, target, status)
		return true
	}
	return false
}

func evaluateRewrites(rules []compiledRewrite, path string) (string, string, int) {
	for _, rw := range rules {
		if !rw.re.MatchString(path) {
			continue
		}
		target := rw.re.ReplaceAllString(path, rw.replacement)
		switch rw.flag {
		case "redirect":
			return path, localRedirectTarget(target), http.StatusFound
		case "permanent":
			return path, localRedirectTarget(target), http.StatusMovedPermanently
		default: // "", "last", "break"
			path = target
			if rw.flag == "last" || rw.flag == "break" {
				return path, "", 0
			}
		}
	}
	return path, "", 0
}

// localRedirectTarget keeps a path-relative rewrite target on this origin. The
// target embeds request path bytes, and browsers read a leading "//" or "/\"
// as a scheme-relative URL, so `/go/(.*)` -> `/$1` must not become a redirect
// to another host. Absolute targets written by the operator are untouched.
func localRedirectTarget(target string) string {
	if !strings.HasPrefix(target, "/") {
		return target
	}
	for len(target) > 1 && (target[1] == '/' || target[1] == '\\') {
		target = "/" + target[2:]
	}
	return target
}

// selectLocation resolves a request to a location within a server, implementing
// ADR 0018 §6: the tiered enumeration with fallthrough. It returns nil when no
// candidate matched. Ordinary misses produce 404; a named pacing policy can
// supply a refusal-only route for HEAD.
func (s *serverRoute) selectLocation(r *http.Request) *locationRoute {
	q := requestQuery{raw: r.URL.RawQuery}
	var selected *locationRoute
	s.eachCandidate(r.URL.Path, func(_ int, loc *locationRoute) bool {
		if ok, _ := loc.predicates.match(r, &q); ok {
			selected = loc
			return true
		}
		return false
	})
	return selected
}

// headPacingRefusal examines the route a POST would select, but never makes
// that route eligible for HEAD dispatch.
func (s *serverRoute) headPacingRefusal(r *http.Request, path string, observe func(int, *locationRoute, bool, predicateFailure)) *locationRoute {
	if r.Method != http.MethodHead || !s.hasNamedDownloadPost {
		return nil
	}
	post := *r
	post.Method = http.MethodPost
	q := requestQuery{raw: r.URL.RawQuery}
	var refused *locationRoute
	s.eachCandidate(path, func(tier int, loc *locationRoute) bool {
		ok, failure := loc.predicates.match(&post, &q)
		if observe != nil {
			observe(tier, loc, ok, failure)
		}
		if ok && loc.namedDownloadPost != "" {
			refused = loc
		}
		return ok
	})
	return refused
}

// eachCandidate visits every location whose path matches, in the frozen order:
//
//	tier 1  exact locations whose path equals the request path, declaration order
//	tier 2  non-root prefix locations whose path is a prefix of it, descending
//	        path length, ties in declaration order
//	tier 3  regex locations whose pattern matches it, declaration order
//	tier 4  `prefix "/"` locations, declaration order
//
// Visiting stops as soon as visit reports that it selected a candidate.
//
// Two properties are load-bearing. Path specificity always outranks predicates:
// predicates filter candidates within a tier and never promote one across tiers
// or across prefix lengths, so no scoring exists anywhere. And declaration order
// is the only tie-breaker, at every tier — the candidate slices (including each
// path's exact-match slice) are built once, in declaration order, and no map is
// iterated in selection.
//
// ADR 0018 §6 folds `prefix "/"` into tier 2 on the stated grounds that a
// candidate of length 1 sorts last among prefixes and therefore "behaves
// exactly as the current sr.fallback does". That is not true, and the
// differential gate the same issue mandates is what shows it: sr.fallback is
// consulted *after* the regex tier, so folding it into tier 2 would let a
// `prefix "/"` location shadow every regex location — the ordinary
// `location /` plus `location ~ \.php$` shape. That is a silent traffic move on
// a very common configuration, which is the one outcome §6 exists to prevent,
// so the catch-all keeps its position and gets its own tier. Everything §6
// actually asks for survives: it is an enumerated candidate with fallthrough,
// it can carry predicates, and duplicates resolve to the first declared rather
// than the last, which is what lint.go has always told the operator.
//
// A request path that is not rooted — the empty path Go gives an authority-form
// CONNECT, or the "*" of a server-wide OPTIONS — matches no tier, including
// this one, and is answered with the router's ordinary 404. §2 depends on that
// property for its CONNECT rule.
func (s *serverRoute) eachCandidate(path string, visit func(tier int, loc *locationRoute) bool) {
	if s.exactByPath != nil {
		for _, loc := range s.exactByPath[path] {
			if visit(1, loc) {
				return
			}
		}
	} else {
		for _, loc := range s.exactLocations {
			if loc.path == path && visit(1, loc) {
				return
			}
		}
	}
	for _, loc := range s.prefixLocations {
		if strings.HasPrefix(path, loc.path) && visit(2, loc) {
			return
		}
	}
	for _, loc := range s.regexLocations {
		if loc.re.MatchString(path) && visit(3, loc) {
			return
		}
	}
	for _, loc := range s.rootLocations {
		if strings.HasPrefix(path, "/") && visit(4, loc) {
			return
		}
	}
}
