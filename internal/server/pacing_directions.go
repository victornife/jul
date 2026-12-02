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

// UploadOnlyChange proves that the candidate changes at least one upload
// pacing input (the [upload_pacing] section, route opt-ins or route timer
// overrides) and nothing else in the serving configuration. Download budget,
// policy and eligibility are then unchanged. Externally loaded inputs are not
// visible here; publication also requires them proven unchanged.
func UploadOnlyChange(current, candidate *config.Config) bool {
	normalized, ok := withUploadInputs(candidate, current, true, true)
	return ok && !sameUploadInputs(current, candidate, true, true) && SameServingConfiguration(current, normalized)
}

// UploadOverrideOnlyChange proves that the candidate changes only route
// timer overrides, with the [upload_pacing] section and route opt-ins
// unchanged. Overrides apply to newly admitted uploads, so neither direction
// needs a fence or drain. Global timer edits remain upload policy changes.
func UploadOverrideOnlyChange(current, candidate *config.Config) bool {
	if uploadPolicy(current) == nil || current.UploadPacing == nil || candidate.UploadPacing == nil ||
		!reflect.DeepEqual(*current.UploadPacing, *candidate.UploadPacing) {
		return false
	}
	normalized, ok := withUploadInputs(candidate, current, false, false)
	return ok && !sameUploadInputs(current, candidate, false, false) && SameServingConfiguration(current, normalized)
}

// withUploadInputs copies cfg with from's upload timers: the section's
// timeouts and each route's overrides. With section it copies the whole
// section, and with methods the route opt-ins too.
func withUploadInputs(cfg, from *config.Config, section, methods bool) (*config.Config, bool) {
	if cfg == nil || from == nil || len(cfg.Servers) != len(from.Servers) {
		return nil, false
	}
	normalized := *cfg
	switch {
	case section:
		normalized.UploadPacing = from.UploadPacing
	case cfg.UploadPacing != nil && from.UploadPacing != nil:
		up := *cfg.UploadPacing
		up.AdmissionTimeout, up.ReadStallTimeout, up.MaxUploadDuration =
			from.UploadPacing.AdmissionTimeout, from.UploadPacing.ReadStallTimeout, from.UploadPacing.MaxUploadDuration
		normalized.UploadPacing = &up
	case cfg.UploadPacing != from.UploadPacing:
		return nil, false
	}
	normalized.Servers = make([]config.ServerConfig, len(cfg.Servers))
	for i, srv := range cfg.Servers {
		if len(srv.Locations) != len(from.Servers[i].Locations) {
			return nil, false
		}
		srv.Locations = slices.Clone(srv.Locations)
		for j := range srv.Locations {
			src := from.Servers[i].Locations[j]
			loc := &srv.Locations[j]
			loc.UploadAdmissionTimeout, loc.UploadReadStallTimeout, loc.UploadMaxDuration =
				src.UploadAdmissionTimeout, src.UploadReadStallTimeout, src.UploadMaxDuration
			if methods {
				loc.UploadPacingMethods = src.UploadPacingMethods
			}
		}
		normalized.Servers[i] = srv
	}
	return &normalized, true
}

// sameUploadInputs compares the inputs withUploadInputs copies, assuming
// equal route counts.
func sameUploadInputs(a, b *config.Config, section, methods bool) bool {
	switch {
	case section:
		if !reflect.DeepEqual(a.UploadPacing, b.UploadPacing) {
			return false
		}
	case a.UploadPacing != nil && b.UploadPacing != nil:
		if a.UploadPacing.AdmissionTimeout != b.UploadPacing.AdmissionTimeout ||
			a.UploadPacing.ReadStallTimeout != b.UploadPacing.ReadStallTimeout ||
			a.UploadPacing.MaxUploadDuration != b.UploadPacing.MaxUploadDuration {
			return false
		}
	}
	for i := range a.Servers {
		for j := range a.Servers[i].Locations {
			x, y := a.Servers[i].Locations[j], b.Servers[i].Locations[j]
			if x.UploadAdmissionTimeout != y.UploadAdmissionTimeout || x.UploadReadStallTimeout != y.UploadReadStallTimeout ||
				x.UploadMaxDuration != y.UploadMaxDuration ||
				(methods && !reflect.DeepEqual(normalizedMethods(x.UploadPacingMethods), normalizedMethods(y.UploadPacingMethods))) {
				return false
			}
		}
	}
	return true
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
