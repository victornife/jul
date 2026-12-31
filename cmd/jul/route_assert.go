// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"golang.org/x/net/http/httpguts"

	"jul/internal/buildcaps"
	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/router"
)

type routeAssertFlags struct {
	candidate string
	fixtures  string
	jsonOut   bool
}

func newRouteAssertFlagSet() (*flag.FlagSet, *routeAssertFlags) {
	fs := flag.NewFlagSet("route-assert", flag.ContinueOnError)
	opts := &routeAssertFlags{}
	fs.StringVar(&opts.candidate, "config", "", "explicit candidate TOML file")
	fs.StringVar(&opts.fixtures, "fixtures", "", "versioned TOML assertion suite")
	fs.BoolVar(&opts.jsonOut, "json", false, "emit stable JSON results")
	return fs, opts
}

type routeAssertSuite struct {
	Version int               `toml:"version"`
	Cases   []routeAssertCase `toml:"cases"`
}

type routeAssertCase struct {
	Name     string             `toml:"name"`
	Listen   string             `toml:"listen"`
	Host     string             `toml:"host"`
	Method   string             `toml:"method"`
	Path     string             `toml:"path"`
	RawQuery string             `toml:"raw_query"`
	Headers  []routeAssertField `toml:"headers"`
	Expect   routeAssertExpect  `toml:"expect"`
}

type routeAssertField struct {
	Name  string  `toml:"name"`
	Value *string `toml:"value"`
}

type routeAssertExpect struct {
	Matched  *bool   `toml:"matched" json:"matched"`
	RouteID  string  `toml:"route_id" json:"route_id,omitempty"`
	Action   string  `toml:"action" json:"action,omitempty"`
	Upstream *string `toml:"upstream" json:"upstream,omitempty"`
}

type routeAssertActual struct {
	Matched       bool   `json:"matched"`
	Listen        string `json:"listen"`
	ServerIndex   int    `json:"server_index"`
	LocationIndex *int   `json:"location_index,omitempty"`
	RouteID       string `json:"route_id,omitempty"`
	Action        string `json:"action,omitempty"`
	Upstream      string `json:"upstream,omitempty"`
}

type routeAssertCaseResult struct {
	Name     string             `json:"name"`
	Category string             `json:"category"`
	Detail   string             `json:"detail,omitempty"`
	Expected routeAssertExpect  `json:"expected"`
	Actual   *routeAssertActual `json:"actual"`
}

type routeAssertReport struct {
	Schema          string                  `json:"schema"`
	Category        string                  `json:"category"`
	CandidateSHA256 string                  `json:"candidate_sha256,omitempty"`
	Detail          string                  `json:"detail,omitempty"`
	Cases           []routeAssertCaseResult `json:"cases"`
}

func cmdRouteAssert(args []string) int {
	fs, opts := newRouteAssertFlagSet()
	if code, ok := parseCommandFlags(fs, "route-assert", args); !ok {
		return code
	}
	report := routeAssertReport{Schema: "jul.route-assert.v1", Cases: []routeAssertCaseResult{}}
	code := checkRouteAssertions(fs, opts, &report)
	var err error
	if opts.jsonOut {
		err = json.NewEncoder(stdout).Encode(report)
	} else {
		err = printRouteAssertReport(report)
	}
	if err != nil {
		fmt.Fprintln(stderr, "route-assert: could not write results:", err)
		return 2
	}
	return code
}

func printRouteAssertReport(report routeAssertReport) error {
	var text strings.Builder
	if report.CandidateSHA256 != "" {
		fmt.Fprintf(&text, "Candidate SHA256: %s\n", report.CandidateSHA256)
	}
	if report.Detail != "" {
		fmt.Fprintf(&text, "%s: %s\n", report.Category, report.Detail)
	}
	for _, result := range report.Cases {
		fmt.Fprintf(&text, "%s: %s", result.Name, result.Category)
		if result.Detail != "" {
			fmt.Fprintf(&text, " (%s)", result.Detail)
		}
		text.WriteByte('\n')
		if result.Category != "passed" {
			expected, _ := json.Marshal(result.Expected)
			actual, _ := json.Marshal(result.Actual)
			fmt.Fprintf(&text, "  expected %s\n  actual   %s\n", expected, actual)
		}
	}
	_, err := fmt.Fprint(stdout, text.String())
	return err
}

func checkRouteAssertions(fs *flag.FlagSet, opts *routeAssertFlags, report *routeAssertReport) int {
	fail := func(category, detail string) int {
		report.Category, report.Detail = category, detail
		return 2
	}
	if fs.NArg() != 0 || opts.candidate == "" || opts.fixtures == "" {
		return fail("invalid_input", "--config and --fixtures are required; positional arguments are not accepted")
	}
	ctx, stop := preflightContext()
	defer stop()
	raw, err := config.ReadBoundedRegularFile(ctx, opts.candidate, 16<<20, false)
	if err != nil {
		return fail("invalid_candidate", "cannot read the candidate as a regular TOML file (16 MiB limit)")
	}
	report.CandidateSHA256 = fmt.Sprintf("%x", sha256.Sum256(raw))
	cfg, err := config.Parse(raw)
	if err != nil {
		// Parser and validator errors can contain literal configuration values.
		return fail("invalid_candidate", "candidate TOML is not valid Jul configuration; inspect it locally with jul lint")
	}
	if field := unresolvedRouteInput(cfg); field != "" {
		return fail("unavailable", field+" uses an unresolved reference; routing inputs must be literal")
	}
	if err := config.ValidateStructure(cfg); err != nil {
		if !config.IsResolved(cfg) {
			return fail("unavailable", "structural validation could not certify the unresolved candidate; verify it separately with jul check")
		}
		return fail("invalid_candidate", "candidate fails structural validation before secret expansion; inspect it locally with jul lint")
	}
	rt, err := router.New(cfg, nil, nil, nil, nil)
	if err != nil {
		return fail("invalid_candidate", "candidate routes cannot be compiled; inspect the configuration locally")
	}
	raw, err = config.ReadBoundedRegularFile(ctx, opts.fixtures, 1<<20, false)
	if err != nil {
		return fail("invalid_fixture", "cannot read the fixture as a regular TOML file (1 MiB limit)")
	}
	var suite routeAssertSuite
	if err := toml.NewDecoder(bytes.NewReader(raw)).DisallowUnknownFields().Decode(&suite); err != nil {
		return fail("invalid_fixture", "fixture has invalid TOML, unknown fields, or incorrect field types")
	}
	if suite.Version != 1 || len(suite.Cases) < 1 || len(suite.Cases) > 1024 {
		return fail("invalid_fixture", "expected version = 1 and between 1 and 1024 cases")
	}
	seen := make(map[string]bool, len(suite.Cases))
	requests := make([]*http.Request, 0, len(suite.Cases))
	for i, c := range suite.Cases {
		req, err := c.request()
		if err != nil {
			return fail("invalid_fixture", fmt.Sprintf("cases[%d]: %v", i, err))
		}
		if seen[c.Name] {
			return fail("invalid_fixture", fmt.Sprintf("cases[%d]: duplicate case name %q", i, c.Name))
		}
		seen[c.Name] = true
		requests = append(requests, req)
	}

	tlsByListen := make(map[string]bool, len(cfg.Servers))
	for _, srv := range cfg.Servers {
		tlsByListen[srv.Listen] = srv.TLS != nil && srv.TLS.Enabled
	}
	report.Category = "passed"
	code := 0
	for i, c := range suite.Cases {
		result := evaluateRouteAssertion(cfg, rt, tlsByListen, c, requests[i])
		report.Cases = append(report.Cases, result)
		switch result.Category {
		case "passed":
		case "mismatch":
			if code == 0 {
				report.Category, code = "mismatch", 1
			}
		default:
			report.Category, code = "indeterminate", 2
		}
	}
	return code
}

var routeAssertName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,95}$`)

func (c routeAssertCase) request() (*http.Request, error) {
	if !routeAssertName.MatchString(c.Name) {
		return nil, errors.New("name must be a nonempty identifier of at most 96 characters")
	}
	if c.Host == "" || !httpguts.ValidHostHeader(c.Host) || config.ContainsSecretRef(c.Host) {
		return nil, errors.New("host must be a literal HTTP Host value")
	}
	if !httpguts.ValidHeaderFieldName(c.Method) || c.Method == http.MethodConnect {
		return nil, errors.New("method must be an HTTP method token other than CONNECT")
	}
	if !strings.HasPrefix(c.Path, "/") || strings.ContainsAny(c.Path, "?# \t\r\n") {
		return nil, errors.New("path must be an escaped absolute path without query or fragment")
	}
	if _, err := url.ParseQuery(c.RawQuery); err != nil || strings.ContainsAny(c.RawQuery, "#\r\n") {
		return nil, errors.New("raw_query must be a valid encoded query without a fragment")
	}
	target := c.Path
	if c.RawQuery != "" {
		target += "?" + c.RawQuery
	}
	var wire strings.Builder
	fmt.Fprintf(&wire, "%s %s HTTP/1.1\r\nHost: %s\r\n", c.Method, target, c.Host)
	for i, f := range c.Headers {
		if !httpguts.ValidHeaderFieldName(f.Name) || strings.EqualFold(f.Name, "Host") ||
			f.Value == nil || !httpguts.ValidHeaderFieldValue(*f.Value) {
			return nil, fmt.Errorf("headers[%d]: expected a valid field name other than Host and a valid value", i)
		}
		fmt.Fprintf(&wire, "%s: %s\r\n", f.Name, *f.Value)
	}
	if c.Expect.Matched == nil {
		return nil, errors.New("expect.matched is required")
	}
	if !*c.Expect.Matched && (c.Expect.RouteID != "" || c.Expect.Action != "" || c.Expect.Upstream != nil) {
		return nil, errors.New("route_id, action, and upstream require expect.matched = true")
	}
	switch c.Expect.Action {
	case "", router.ActionStatic, router.ActionProxy, router.ActionFastCGI, router.ActionRedirect,
		router.ActionReturn, router.ActionDeny, router.ActionGRPCTranscode, router.ActionPlugin, "grpc", "uwsgi":
	default:
		return nil, errors.New("expect.action is not a supported configured action")
	}
	if config.ContainsSecretRef(c.Expect.RouteID) ||
		(c.Expect.Upstream != nil && config.ContainsSecretRef(*c.Expect.Upstream)) {
		return nil, errors.New("expected identifiers must be literal")
	}
	wire.WriteString("\r\n")
	req, err := http.ReadRequest(bufio.NewReader(strings.NewReader(wire.String())))
	if err != nil {
		return nil, errors.New("fixture is not a valid HTTP/1.1 request")
	}
	return req, nil
}

func evaluateRouteAssertion(cfg *config.Config, rt *router.Router, tlsByListen map[string]bool, c routeAssertCase, req *http.Request) routeAssertCaseResult {
	result := routeAssertCaseResult{Name: c.Name, Expected: c.Expect}
	listen := c.Listen
	if listen == "" {
		// The production router has a default server on every listener.
		if len(tlsByListen) > 1 {
			result.Category, result.Detail = "ambiguous", "multiple HTTP listeners can accept this host; set listen explicitly"
			return result
		}
		for addr := range tlsByListen {
			listen = addr
		}
	}
	if useTLS, ok := tlsByListen[listen]; !ok {
		result.Category, result.Detail = "unavailable", "listen does not identify a configured HTTP listener"
		return result
	} else if useTLS {
		req.TLS = &tls.ConnectionState{}
	}
	serverIndex, locationIndex, policyOnly := rt.SelectListener(listen, req)
	if serverIndex < 0 {
		result.Category, result.Detail = "unavailable", "no HTTP server can accept the host on this listener"
		return result
	}
	srv := &cfg.Servers[serverIndex]
	if srv.RedirectHTTPS != 0 && req.TLS == nil {
		result.Category, result.Detail = "unavailable", "listener redirects to HTTPS before selecting a route"
		return result
	}
	if !fixedRouteRequestID(req) && slices.ContainsFunc(srv.Locations, routeUsesRequestID) {
		result.Category, result.Detail = "unavailable", "this server matches X-Request-ID; supply one valid fixture value instead of a generated ID"
		return result
	}
	if policyOnly {
		result.Category, result.Detail = "unavailable", "request selects a policy-only pacing refusal, not an application route"
		return result
	}
	actual := &routeAssertActual{Matched: locationIndex >= 0, Listen: listen, ServerIndex: serverIndex}
	result.Actual = actual
	if actual.Matched {
		loc := srv.Locations[locationIndex]
		action, err := router.ActionOf(loc)
		if err != nil {
			result.Category, result.Detail = "unavailable", "selected location does not have a supported action"
			return result
		}
		switch {
		case loc.GRPC:
			action = "grpc"
		case loc.UWSGIPass != "":
			action = "uwsgi"
		}
		if loc.RouteID != nil {
			actual.RouteID = *loc.RouteID
		}
		actual.LocationIndex = &locationIndex
		actual.Action = action
		actual.Upstream = assertedUpstream(cfg, loc)
		caps := buildcaps.Compiled()
		switch {
		case (loc.GRPC || loc.GRPCTranscode != nil) && !caps.GRPC:
			result.Category, result.Detail = "unavailable", "selected action requires a grpc build"
			return result
		case action == router.ActionPlugin && !caps.WASMPlugins:
			result.Category, result.Detail = "unavailable", "selected action requires a wasmplugins build"
			return result
		}
	}

	result.Category = "passed"
	want := c.Expect
	switch {
	case actual.Matched != *want.Matched:
		result.Category, result.Detail = "mismatch", "matched differs"
	case want.RouteID != "" && actual.RouteID == "":
		result.Category, result.Detail = "unavailable", "selected route has no stable route_id"
	case want.RouteID != "" && actual.RouteID != want.RouteID:
		result.Category, result.Detail = "mismatch", "route_id differs"
	case want.Action != "" && actual.Action != want.Action:
		result.Category, result.Detail = "mismatch", "action differs"
	case want.Upstream != nil && actual.Upstream != *want.Upstream:
		result.Category, result.Detail = "mismatch", "upstream differs"
	}
	return result
}

func fixedRouteRequestID(req *http.Request) bool {
	values := req.Header.Values(middleware.HeaderRequestID)
	return len(values) == 1 && middleware.ValidRequestID(values[0])
}

func routeUsesRequestID(loc config.LocationConfig) bool {
	return slices.ContainsFunc(loc.Match.Headers, func(h config.HeaderMatch) bool {
		return strings.EqualFold(strings.TrimSpace(h.Name), middleware.HeaderRequestID)
	})
}

func assertedUpstream(cfg *config.Config, loc config.LocationConfig) string {
	var name string
	switch {
	case loc.ProxyPass != "":
		if u, err := url.Parse(loc.ProxyPass); err == nil {
			name = u.Host
		}
	case loc.FastCGIPass != "":
		name = loc.FastCGIPass
	case loc.UWSGIPass != "":
		name = loc.UWSGIPass
	case loc.GRPCTranscode != nil:
		name = loc.GRPCTranscode.Target
	}
	if slices.ContainsFunc(cfg.Upstreams, func(up config.UpstreamConfig) bool { return up.Name == name }) {
		return name
	}
	return ""
}

func unresolvedRouteInput(cfg *config.Config) string {
	unresolved := config.ContainsSecretRef
	for i, pool := range cfg.Upstreams {
		if unresolved(pool.Name) {
			return fmt.Sprintf("upstreams[%d].name", i)
		}
	}
	for i, srv := range cfg.Servers {
		if unresolved(srv.Listen) || slices.ContainsFunc(srv.ServerNames, unresolved) {
			return fmt.Sprintf("servers[%d] listener or host", i)
		}
		for j, loc := range srv.Locations {
			m := loc.Match
			matcherRef := unresolved(m.Type) || unresolved(m.Path) || slices.ContainsFunc(m.Methods, unresolved) ||
				slices.ContainsFunc(m.Headers, func(h config.HeaderMatch) bool {
					return unresolved(h.Name) || unresolved(h.Op) || h.Value != nil && unresolved(*h.Value)
				}) || slices.ContainsFunc(m.Query, func(q config.QueryMatch) bool {
				return unresolved(q.Name) || unresolved(q.Op) || q.Value != nil && unresolved(*q.Value)
			})
			if matcherRef || loc.RouteID != nil && unresolved(*loc.RouteID) ||
				unresolved(loc.ProxyPass) || unresolved(loc.FastCGIPass) || unresolved(loc.UWSGIPass) ||
				unresolved(loc.Root) || unresolved(loc.Redirect) || unresolved(loc.Plugin) ||
				loc.GRPCTranscode != nil && unresolved(loc.GRPCTranscode.Target) {
				return fmt.Sprintf("servers[%d].locations[%d] matcher, identity or action target", i, j)
			}
		}
	}
	return ""
}
