// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"crypto/tls"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/router"
	"jul/internal/websocketx"
)

// pacingDirection describes one independent process-wide body budget. The
// directions never share credit, waiters, grants or transition fences.
type pacingDirection struct {
	name       string
	manager    *downloadbudget.Manager
	pools      *downloadbudget.SubpoolManager
	policy     func(*config.Config) *downloadbudget.Policy
	poolConfig func(*config.Config) (downloadbudget.Policy, []downloadbudget.SubpoolPolicy, bool)
	routeScope func(*config.Config) (func(any) pacingRouteState, error)
	// scopeEqual proves that route eligibility for this direction is unchanged.
	scopeEqual func(current, candidate *config.Config) bool
	// scoped publications fence and drain only the requests whose
	// eligibility the candidate's actual route selection changes.
	scoped bool
}

// pacingDirections returns the directions in lock order: upload selections and
// publications always wrap download ones, never the reverse.
func pacingDirections() [2]pacingDirection {
	return [2]pacingDirection{
		{name: "upload", policy: uploadPolicy,
			poolConfig: uploadPoolConfig, routeScope: uploadRouteScope, scopeEqual: UploadPacingScopeEqual, scoped: true},
		{name: "download", policy: downloadPolicy,
			poolConfig: downloadPoolConfig, routeScope: downloadRouteScope, scopeEqual: DownloadPacingScopeEqual},
	}
}

func (s *Server) pacingDirections() [2]pacingDirection {
	directions := pacingDirections()
	directions[0].manager, directions[0].pools = s.UploadBudget, s.UploadSubpools
	directions[1].manager, directions[1].pools = s.DownloadBudget, s.DownloadSubpools
	return directions
}

func (d pacingDirection) selectionInputsChanged(before, after *config.Config) (policy, routes bool) {
	return !sameDownloadPolicy(d.policy(before), d.policy(after)), !d.scopeEqual(before, after)
}

// PacingFenceInputs describes configuration inputs to scoped publication.
// It does not predict external-input changes or match future requests.
func PacingFenceInputs(direction string, before, after *config.Config) (policy, routes bool) {
	for _, d := range pacingDirections() {
		if d.name == direction {
			policy, routes = d.selectionInputsChanged(before, after)
			return policy || (d.scoped && uploadGlobalTimersChanged(before, after)), routes
		}
	}
	return false, false
}

type pacingRouteState struct {
	eligible bool
	binding  string
	identity string
}

func pacingRouteIdentities(cfg *config.Config) map[[2]int]string {
	ids := make(map[[2]int]string)
	for i, srv := range cfg.Servers {
		hosts := slices.Clone(srv.ServerNames)
		slices.Sort(hosts)
		hostKey := strings.Join(hosts, ",")
		for j := range srv.Locations {
			loc := &srv.Locations[j]
			if action, err := router.ActionOf(*loc); err == nil {
				ids[[2]int{i, j}] = strings.Join([]string{
					srv.Listen, hostKey, literalRouteID(*loc), publishLocationKey(loc), action,
				}, "\x00")
			}
		}
	}
	return ids
}

// pacingRequestScope retains only immutable inputs used for route selection.
type pacingRequestScope struct {
	addr, method, host, proto string
	url                       url.URL
	header                    http.Header
	inlineHeaders             [4]struct{ name, value string }
	inlineCount               int
	tls                       *tls.ConnectionState
	major, minor              int
}

func newPacingRequestScope(addr string, r *http.Request) *pacingRequestScope {
	scope := &pacingRequestScope{
		addr: addr, method: r.Method, host: r.Host, proto: r.Proto,
		url: *r.URL, tls: r.TLS,
		major: r.ProtoMajor, minor: r.ProtoMinor,
	}
	// Store small snapshots inline; only publication needs a header map.
	for name, values := range r.Header {
		if len(values) == 0 || len(values) > len(scope.inlineHeaders)-scope.inlineCount {
			scope.header = r.Header.Clone()
			clear(scope.inlineHeaders[:])
			scope.inlineCount = 0
			break
		}
		for _, value := range values {
			entry := &scope.inlineHeaders[scope.inlineCount]
			entry.name, entry.value = name, value
			scope.inlineCount++
		}
	}
	return scope
}

func (s *pacingRequestScope) request() http.Request {
	header := s.header
	if s.inlineCount != 0 {
		header = make(http.Header, s.inlineCount)
		for _, entry := range s.inlineHeaders[:s.inlineCount] {
			header[entry.name] = append(header[entry.name], entry.value)
		}
	}
	return http.Request{
		Method: s.method, Host: s.host, URL: &s.url, Header: header, TLS: s.tls,
		Proto: s.proto, ProtoMajor: s.major, ProtoMinor: s.minor,
	}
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
		s, ok := scope.(*pacingRequestScope)
		if !ok {
			return true
		}
		req := s.request()
		server, location, ok := rt.Select(s.addr, &req)
		if !ok || server >= len(cfg.Servers) || location >= len(cfg.Servers[server].Locations) {
			return false
		}
		return slices.Contains(cfg.Servers[server].Locations[location].UploadPacingMethods, s.method)
	}, nil
}

func uploadPolicy(cfg *config.Config) *downloadbudget.Policy {
	if cfg == nil || cfg.UploadPacing == nil || !cfg.UploadPacing.Enabled {
		return nil
	}
	return &downloadbudget.Policy{Rate: cfg.UploadPacing.RateBytesPerSecond, Burst: cfg.UploadPacing.BurstBytes}
}

func downloadPoolConfig(cfg *config.Config) (downloadbudget.Policy, []downloadbudget.SubpoolPolicy, bool) {
	if cfg == nil || cfg.DownloadPacing == nil {
		return pacingPoolConfig(0, 0, nil, false)
	}
	return pacingPoolConfig(
		cfg.DownloadPacing.RateBytesPerSecond, cfg.DownloadPacing.BurstBytes,
		cfg.DownloadPacing.Subpools, cfg.DownloadPacing.LendUnusedCapacity,
	)
}

func uploadPoolConfig(cfg *config.Config) (downloadbudget.Policy, []downloadbudget.SubpoolPolicy, bool) {
	if cfg == nil || cfg.UploadPacing == nil {
		return pacingPoolConfig(0, 0, nil, false)
	}
	return pacingPoolConfig(
		cfg.UploadPacing.RateBytesPerSecond, cfg.UploadPacing.BurstBytes,
		cfg.UploadPacing.Subpools, cfg.UploadPacing.LendUnusedCapacity,
	)
}

func (d pacingDirection) resolvedPoolConfig(cfg *config.Config) (downloadbudget.Policy, []downloadbudget.SubpoolPolicy, bool) {
	if d.policy(cfg) == nil {
		// Saved disabled settings are not a policy for draining transfers.
		// Retired children keep their own limits until their last slot settles.
		return d.pools.Snapshot().Policy, nil, false
	}
	return d.poolConfig(cfg)
}

func pacingPoolConfig(rate, burst int64, configured map[string]config.PacingSubpoolConfig, lendUnused bool) (downloadbudget.Policy, []downloadbudget.SubpoolPolicy, bool) {
	children := make([]downloadbudget.SubpoolPolicy, 0, len(configured))
	for name, child := range configured {
		children = append(children, downloadbudget.SubpoolPolicy{
			Name:                       name,
			Policy:                     downloadbudget.Policy{Rate: child.RateBytesPerSecond, Burst: child.BurstBytes},
			ReservedRateBytesPerSecond: child.ReservedRateBytesPerSecond,
		})
	}
	slices.SortFunc(children, func(a, b downloadbudget.SubpoolPolicy) int {
		return strings.Compare(a.Name, b.Name)
	})
	return downloadbudget.Policy{Rate: rate, Burst: burst}, children, lendUnused
}

func downloadRouteScope(cfg *config.Config) (func(any) pacingRouteState, error) {
	rt, err := router.New(cfg, nil, nil, nil, nil)
	if err != nil {
		return nil, err
	}
	identities := pacingRouteIdentities(cfg)
	return func(scope any) pacingRouteState {
		s, ok := scope.(*pacingRequestScope)
		if !ok {
			return pacingRouteState{}
		}
		req := s.request()
		i, j, found := rt.Select(s.addr, &req)
		if !found || i >= len(cfg.Servers) || j >= len(cfg.Servers[i].Locations) {
			return pacingRouteState{}
		}
		loc := cfg.Servers[i].Locations[j]
		action, actionErr := router.ActionOf(loc)
		if actionErr != nil || !router.DownloadPacingEligible(loc, action) {
			return pacingRouteState{}
		}
		methodEligible := s.method == http.MethodGet || s.method == http.MethodHead ||
			(s.method == http.MethodPost && loc.DownloadPacingPost) ||
			websocketx.ValidExtendedRequest(&req)
		if restricted := config.NamedPacingMethods(cfg, loc); restricted != nil {
			methodEligible = methodEligible && slices.Contains(restricted, s.method)
		}
		binding := loc.DownloadPacingSubpool
		if s.method == http.MethodHead {
			binding = ""
		}
		return pacingRouteState{
			eligible: methodEligible, binding: binding,
			identity: identities[[2]int{i, j}],
		}
	}, nil
}

func uploadRouteScope(cfg *config.Config) (func(any) pacingRouteState, error) {
	rt, err := router.New(cfg, nil, nil, nil, nil)
	if err != nil {
		return nil, err
	}
	identities := pacingRouteIdentities(cfg)
	return func(scope any) pacingRouteState {
		s, ok := scope.(*pacingRequestScope)
		if !ok {
			return pacingRouteState{}
		}
		req := s.request()
		i, j, found := rt.Select(s.addr, &req)
		if !found || i >= len(cfg.Servers) || j >= len(cfg.Servers[i].Locations) {
			return pacingRouteState{}
		}
		loc := cfg.Servers[i].Locations[j]
		action, actionErr := router.ActionOf(loc)
		if actionErr != nil || loc.GRPC || loc.Withdrawn || action != router.ActionProxy ||
			!slices.Contains(loc.UploadPacingMethods, s.method) {
			return pacingRouteState{}
		}
		if restricted := config.NamedPacingMethods(cfg, loc); restricted != nil && !slices.Contains(restricted, s.method) {
			return pacingRouteState{}
		}
		return pacingRouteState{
			eligible: true, binding: loc.UploadPacingSubpool,
			identity: identities[[2]int{i, j}],
		}
	}, nil
}

func (d pacingDirection) scopePredicates(current, candidate *config.Config) (func(any) (bool, bool), error) {
	beforeStateFn, err := d.routeScope(current)
	if err != nil {
		return nil, err
	}
	afterStateFn, err := d.routeScope(candidate)
	if err != nil {
		return nil, err
	}
	beforePolicy, afterPolicy := d.policy(current), d.policy(candidate)
	beforeActive, afterActive := beforePolicy != nil, afterPolicy != nil
	globalChanged := !sameDownloadPolicy(beforePolicy, afterPolicy)
	if d.scoped {
		globalChanged = globalChanged || uploadGlobalTimersChanged(current, candidate)
	}
	_, beforePools, _ := d.poolConfig(current)
	_, afterPools, _ := d.poolConfig(candidate)
	sameGlobalCanContinue := !d.scoped || (len(beforePools) == 0 && len(afterPools) == 0)
	return func(scope any) (bool, bool) {
		beforeState, afterState := beforeStateFn(scope), afterStateFn(scope)
		stateChanged := beforeState.eligible != afterState.eligible ||
			beforeState.binding != afterState.binding ||
			beforeState.identity != afterState.identity
		affected := globalChanged || stateChanged
		// Rate or burst edits keep the pacing budget for unchanged routes.
		// Fence new selections while publishing, but let those streams finish
		// on the same budget without delaying the reload.
		drain := afterActive && afterState.eligible && (!beforeActive || stateChanged)
		// An already-paced Global request retains the same parent even if
		// a different handler would serve it after publication.
		if sameGlobalCanContinue && beforeActive && beforeState.eligible && beforeState.binding == "" && afterState.binding == "" {
			drain = false
		}
		return affected && (beforeActive && beforeState.eligible || afterActive && afterState.eligible),
			drain
	}, nil
}

func uploadGlobalTimersChanged(current, candidate *config.Config) bool {
	a, b := current.UploadPacing, candidate.UploadPacing
	return a != nil && b != nil && (a.AdmissionTimeout != b.AdmissionTimeout ||
		a.ReadStallTimeout != b.ReadStallTimeout || a.MaxUploadDuration != b.MaxUploadDuration)
}

func poolConfigsEqual(dir pacingDirection, a, b *config.Config) bool {
	if dir.pools == nil {
		return true
	}
	pa, ca, lendA := dir.poolConfig(a)
	pb, cb, lendB := dir.poolConfig(b)
	if pa != pb || lendA != lendB || len(ca) != len(cb) {
		return false
	}
	for i := range ca {
		if ca[i] != cb[i] {
			return false
		}
	}
	return true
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
				x.Withdrawn != y.Withdrawn ||
				!reflect.DeepEqual(normalizedMethods(x.UploadPacingMethods), normalizedMethods(y.UploadPacingMethods)) ||
				x.UploadPacingSubpool != y.UploadPacingSubpool ||
				!reflect.DeepEqual(config.NamedPacingMethods(current, x), config.NamedPacingMethods(candidate, y)) {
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
	if current.DownloadPacing != nil && candidate.DownloadPacing != nil {
		oldPools, nextPools := current.DownloadPacing, candidate.DownloadPacing
		poolsChanged := oldPools.LendUnusedCapacity != nextPools.LendUnusedCapacity ||
			!reflect.DeepEqual(oldPools.Subpools, nextPools.Subpools)
		if poolsChanged {
			if before != nil && *before != *after {
				return false
			}
			next := *nextPools
			next.LendUnusedCapacity = oldPools.LendUnusedCapacity
			next.Subpools = oldPools.Subpools
			normalized.DownloadPacing = &next
			changed = true
		}
	}
	if before != nil && *before != *after {
		changed = true
		download := *candidate.DownloadPacing
		download.RateBytesPerSecond, download.BurstBytes = before.Rate, before.Burst
		normalized.DownloadPacing = &download
	}
	before, after = uploadPolicy(current), uploadPolicy(candidate)
	if (before == nil) != (after == nil) {
		return false
	}
	if current.UploadPacing != nil && candidate.UploadPacing != nil {
		oldPools, nextPools := current.UploadPacing, candidate.UploadPacing
		poolsChanged := oldPools.LendUnusedCapacity != nextPools.LendUnusedCapacity ||
			!reflect.DeepEqual(oldPools.Subpools, nextPools.Subpools)
		if poolsChanged {
			if before != nil && *before != *after {
				return false
			}
			next := *nextPools
			next.LendUnusedCapacity = oldPools.LendUnusedCapacity
			next.Subpools = oldPools.Subpools
			normalized.UploadPacing = &next
			changed = true
		}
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
// pacing input (the [upload_pacing] section, route bindings, opt-ins or timer
// overrides) and nothing else in the serving configuration. Named upload
// inputs can still change download eligibility. Publication checks that
// scope separately and also requires unchanged externally loaded inputs.
func UploadOnlyChange(current, candidate *config.Config) bool {
	normalized, ok := withUploadInputs(candidate, current, true, true)
	return ok && !sameUploadInputs(current, candidate, true, true) && SameServingConfiguration(current, normalized)
}

// DownloadPoolOnlyChange proves that the only serving edits are to download
// pool scheduling, definitions, or route bindings.
func DownloadPoolOnlyChange(current, candidate *config.Config) bool {
	if current == nil || candidate == nil || len(current.Servers) != len(candidate.Servers) {
		return false
	}
	normalized := *candidate
	normalized.Servers = slices.Clone(candidate.Servers)
	changed := false
	if before, after := current.DownloadPacing, candidate.DownloadPacing; before != nil && after != nil &&
		(before.LendUnusedCapacity != after.LendUnusedCapacity || !reflect.DeepEqual(before.Subpools, after.Subpools)) {
		policy := *after
		policy.LendUnusedCapacity = before.LendUnusedCapacity
		policy.Subpools = before.Subpools
		normalized.DownloadPacing = &policy
		changed = true
	}
	for i := range normalized.Servers {
		before, after := current.Servers[i].Locations, candidate.Servers[i].Locations
		if len(before) != len(after) {
			return false
		}
		var locations []config.LocationConfig
		for j := range after {
			if before[j].DownloadPacingSubpool == after[j].DownloadPacingSubpool {
				continue
			}
			if locations == nil {
				locations = slices.Clone(after)
				normalized.Servers[i].Locations = locations
			}
			locations[j].DownloadPacingSubpool = before[j].DownloadPacingSubpool
			changed = true
		}
	}
	return changed && SameServingConfiguration(current, &normalized)
}

// FlatDownloadPacingDrains reports when the legacy flat fence may need to
// drain previously unpaced requests. In-place tuning is handled separately.
func FlatDownloadPacingDrains(current, candidate *config.Config) bool {
	before, after := downloadPolicy(current), downloadPolicy(candidate)
	return after != nil && (!sameDownloadPolicy(before, after) || !compareDownloadPacingScope(current, candidate, true))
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
// section, and with methods the route opt-ins and bindings too.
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
				loc.UploadPacingSubpool = src.UploadPacingSubpool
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
				(methods && (x.UploadPacingSubpool != y.UploadPacingSubpool ||
					!reflect.DeepEqual(normalizedMethods(x.UploadPacingMethods), normalizedMethods(y.UploadPacingMethods)))) {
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

func commitSubpoolConfigurations(configurations []*downloadbudget.SubpoolConfiguration, publish func()) {
	if len(configurations) == 0 {
		if publish != nil {
			publish()
		}
		return
	}
	configurations[0].CommitWith(func() {
		commitSubpoolConfigurations(configurations[1:], publish)
	})
}

func releaseSubpoolConfigurations(configurations []*downloadbudget.SubpoolConfiguration) {
	for _, configuration := range configurations {
		configuration.Release()
	}
}
