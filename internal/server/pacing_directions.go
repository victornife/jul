// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"net/http"
	"reflect"
	"slices"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/router"
)

// pacingDirection describes one independent process-wide body budget. The
// directions never share credit, waiters, grants or transition fences.
type pacingDirection struct {
	name    string
	manager *downloadbudget.Manager
	policy  func(*config.Config) *downloadbudget.Policy
	// scopeEqual proves that route eligibility for this direction is unchanged.
	scopeEqual func(current, candidate *config.Config) bool
	// scoped publications fence and drain only the requests whose
	// eligibility the candidate's actual route selection changes.
	scoped bool
}

// pacingDirections returns the directions in lock order: upload selections and
// publications always wrap download ones, never the reverse.
func (s *Server) pacingDirections() []pacingDirection {
	return []pacingDirection{
		{name: "upload", manager: s.UploadBudget, policy: uploadPolicy, scopeEqual: UploadPacingScopeEqual, scoped: true},
		{name: "download", manager: s.DownloadBudget, policy: downloadPolicy, scopeEqual: DownloadPacingScopeEqual},
	}
}

// uploadScope is the immutable routing input of one upload candidate, so a
// publication can ask the candidate's router whether it would pace it.
type uploadScope struct {
	addr string
	req  *http.Request
}

func newUploadScope(addr string, r *http.Request) *uploadScope {
	u := *r.URL
	return &uploadScope{addr: addr, req: &http.Request{
		Method: r.Method, Host: r.Host, URL: &u, Header: r.Header.Clone(), TLS: r.TLS,
		Proto: r.Proto, ProtoMajor: r.ProtoMajor, ProtoMinor: r.ProtoMinor,
	}}
}

// uploadEligibility reports whether cfg paces a scoped upload: upload pacing
// is enabled and the route cfg selects for it opts its method in.
func uploadEligibility(cfg *config.Config) (func(any) bool, error) {
	if uploadPolicy(cfg) == nil {
		return func(any) bool { return false }, nil
	}
	rt, err := router.New(cfg, nil, nil, nil, nil)
	if err != nil {
		return nil, err
	}
	return func(scope any) bool {
		s, ok := scope.(*uploadScope)
		if !ok {
			return true
		}
		server, location, ok := rt.Select(s.addr, s.req)
		if !ok || server >= len(cfg.Servers) || location >= len(cfg.Servers[server].Locations) {
			return false
		}
		return slices.Contains(cfg.Servers[server].Locations[location].UploadPacingMethods, s.req.Method)
	}, nil
}

func uploadPolicy(cfg *config.Config) *downloadbudget.Policy {
	if cfg == nil || cfg.UploadPacing == nil || !cfg.UploadPacing.Enabled {
		return nil
	}
	return &downloadbudget.Policy{Rate: cfg.UploadPacing.RateBytesPerSecond, Burst: cfg.UploadPacing.BurstBytes}
}

// UploadPacingScopeEqual compares ordered route selection and the actions and
// method opt-ins that determine upload eligibility.
func UploadPacingScopeEqual(current, candidate *config.Config) bool {
	if current == nil || candidate == nil || len(current.Servers) != len(candidate.Servers) {
		return false
	}
	for i := range current.Servers {
		a, b := current.Servers[i], candidate.Servers[i]
		if a.Listen != b.Listen || !reflect.DeepEqual(a.ServerNames, b.ServerNames) ||
			(a.RedirectHTTPS != 0) != (b.RedirectHTTPS != 0) || len(a.Locations) != len(b.Locations) {
			return false
		}
		for j := range a.Locations {
			x, y := a.Locations[j], b.Locations[j]
			xAction, xErr := router.ActionOf(x)
			yAction, yErr := router.ActionOf(y)
			if !reflect.DeepEqual(x.Match, y.Match) || x.GRPC != y.GRPC ||
				xErr != nil || yErr != nil || xAction != yAction ||
				!reflect.DeepEqual(normalizedMethods(x.UploadPacingMethods), normalizedMethods(y.UploadPacingMethods)) {
				return false
			}
		}
	}
	return true
}

func normalizedMethods(methods []string) map[string]bool {
	out := make(map[string]bool, len(methods))
	for _, m := range methods {
		out[m] = true
	}
	return out
}

// PacingTuningOnly proves that enabled rate/burst edits in one or both
// directions are the only effective serving configuration change. Lifecycle's
// keyed extraction can collapse ordered or duplicate routes and backends, so
// the same comparisons used by serving-change assessment are required here.
func PacingTuningOnly(current, candidate *config.Config) bool {
	if current == nil || candidate == nil {
		return false
	}
	normalized := *candidate
	changed := false
	before, after := downloadPolicy(current), downloadPolicy(candidate)
	if (before == nil) != (after == nil) {
		return false
	}
	if before != nil && *before != *after {
		changed = true
		normalized.DownloadPacing = current.DownloadPacing
	}
	before, after = uploadPolicy(current), uploadPolicy(candidate)
	if (before == nil) != (after == nil) {
		return false
	}
	if before != nil && *before != *after {
		changed = true
		up := *candidate.UploadPacing
		up.RateBytesPerSecond, up.BurstBytes = before.Rate, before.Burst
		normalized.UploadPacing = &up
	}
	return changed && SameServingConfiguration(current, &normalized)
}

// uploadOnlyChange proves that the candidate differs from current only in
// upload pacing inputs: the [upload_pacing] section and route opt-ins. Download
// budget, policy and eligibility are then unchanged, so the download direction
// needs no publication and no fence.
func uploadOnlyChange(current, candidate *config.Config) bool {
	if current == nil || candidate == nil || len(current.Servers) != len(candidate.Servers) {
		return false
	}
	normalized := *candidate
	normalized.UploadPacing = current.UploadPacing
	normalized.Servers = make([]config.ServerConfig, len(candidate.Servers))
	for i, srv := range candidate.Servers {
		if len(srv.Locations) != len(current.Servers[i].Locations) {
			return false
		}
		srv.Locations = slices.Clone(srv.Locations)
		for j := range srv.Locations {
			srv.Locations[j].UploadPacingMethods = current.Servers[i].Locations[j].UploadPacingMethods
		}
		normalized.Servers[i] = srv
	}
	return SameServingConfiguration(current, &normalized)
}

// commitPacingPublications publishes nested in lock order so a request selects
// every direction's budget and its handler generation from one publication.
func commitPacingPublications(publications []*downloadbudget.Publication, publish func()) {
	if len(publications) == 0 {
		if publish != nil {
			publish()
		}
		return
	}
	publications[0].CommitWith(func() {
		commitPacingPublications(publications[1:], publish)
	})
}

func releasePacingPublications(publications []*downloadbudget.Publication) {
	for _, publication := range publications {
		publication.Release()
	}
}
