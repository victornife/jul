// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"encoding/json"
	"net/url"
	"path"
	"reflect"
	"strconv"
	"strings"
	"time"

	"jul/internal/adminapi"
	"jul/internal/backendtls"
	"jul/internal/config"
	"jul/internal/redact"
	"jul/internal/server"
	"jul/internal/upstream"
)

const maxProposalConsumers = 32

type proposalRecipe struct {
	op         patchRequest
	edit       adminapi.ProposalEdit
	consumer   []adminapi.ProposalRouteConsumer
	verify     string
	targetPool *adminapi.DiagnoseRequest
	warning    string
	pluginBase config.PluginConfig
}

func proposalText(value string, maxBytes int) bool {
	if value == "" || len(value) > maxBytes || config.ContainsSecretRef(value) ||
		redact.Global().Overlaps(value) || redactTarget(value) != value {
		return false
	}
	for _, c := range value {
		if c < ' ' || c > '~' {
			return false
		}
	}
	return true
}

func proposalPathLiteral(value string) bool {
	return proposalText(value, 256) && strings.HasPrefix(value, "/") &&
		strings.Trim(value, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/_.-") == "" &&
		(path.Clean(value) == value || path.Clean(value)+"/" == value && value != "//")
}

func proposalRouteOperation(state *config.Config, routeID string) (patchRequest, bool) {
	sel, ok := proposalRouteSelector(state, routeID)
	if !ok || !proposalText(routeID, 64) || !proposalText(sel.Listen, 261) ||
		!proposalText(sel.Path, 2048) || !proposalServerNamesDisclosable(sel.ServerNames) {
		return patchRequest{}, false
	}
	return patchRequest{Listen: sel.Listen, ServerNames: sel.ServerNames, MatchType: sel.MatchType, Path: sel.Path}, true
}

func proposalServerNamesDisclosable(names []string) bool {
	if len(names) > 32 {
		return false
	}
	for _, name := range names {
		if !proposalText(name, 261) {
			return false
		}
	}
	return true
}

func (s *Server) deriveProposal(state MutationBaseline, live server.LiveSnapshot, finding adminapi.Diagnosis, req adminapi.SelectiveProposal) (proposalRecipe, *adminapi.Error) {
	switch req.Recipe {
	case adminapi.ProposalRouteTarget:
		return s.deriveTargetProposal(state.Config, live, finding, req.Intent)
	case adminapi.ProposalHealthPath:
		return deriveHealthProposal(state.Config, live.EffectiveConfig, finding, req.Intent)
	case adminapi.ProposalRouteRate:
		return s.deriveRateProposal(state, live, finding, req.Intent)
	case adminapi.ProposalBackendTLSName:
		return s.deriveBackendTLSNameProposal(state.Config, live, finding, req.Intent)
	case adminapi.ProposalGRPCUnaryMapping:
		return s.deriveGRPCMappingProposal(state.Config, live, finding, req.Intent)
	default:
		return proposalRecipe{}, adminapi.Errorf(adminapi.CodeInvalidRequest, "Unsupported proposal recipe.")
	}
}

func proposalTLSName(name string) bool {
	if !proposalText(name, 253) {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' ||
			strings.Trim(label, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-") != "" {
			return false
		}
	}
	return true
}

func (s *Server) deriveBackendTLSNameProposal(source *config.Config, live server.LiveSnapshot, f adminapi.Diagnosis, intent adminapi.ProposalIntent) (proposalRecipe, *adminapi.Error) {
	id := proposalEvidenceRoute(f)
	op, ok := proposalRouteOperation(source, id)
	sim, _ := s.simulateServing(live, f.Scope)
	if !ok || sim.Selected == nil || sim.Selected.Action != "proxy" || sim.Location == nil ||
		routeID(sim.Location) != id || sim.Location.GRPC || sim.TargetRedacted || !sim.BackendsKnown ||
		len(sim.Backends) != 1 || sim.Backends[0] != intent.Member {
		return proposalIneligible("The failed backend must be the sole static member of one unambiguous HTTP proxy route.")
	}
	i, j, _ := proposalRouteIndex(source, id)
	loc := &source.Servers[i].Locations[j]
	u, err := url.Parse(loc.ProxyPass)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.ForceQuery ||
		u.RawQuery != "" || u.Fragment != "" || !proposalText(loc.ProxyPass, 1024) ||
		loc.ProxyPass != sim.Location.ProxyPass {
		return proposalIneligible("The current route must name the same disclosed HTTPS target in source and serving configuration.")
	}
	if sim.Selected.Upstream != "" {
		if _, ok := uniqueUpstreamIndex(live.EffectiveConfig, sim.Selected.Upstream); !ok {
			return proposalIneligible("The selected upstream is not unique.")
		}
	}
	policy, serving := loc.BackendTLS, sim.Location.BackendTLS
	if policy == nil || serving == nil || policy.InsecureSkipVerify || serving.InsecureSkipVerify ||
		policy.ServerName != serving.ServerName || !proposalTLSName(policy.ServerName) ||
		strings.EqualFold(policy.ServerName, intent.ServerName) {
		return proposalIneligible("The correction requires an existing verified route-local policy and a different literal server name. Shared or implicit policies require native configuration review.")
	}
	if !proposalBackendTLSCurrent(live, id) {
		return proposalRecipe{}, proposalStale("The backend TLS trust material does not match the installed policy; reconcile it before reviewing.")
	}
	op.Op, op.ServerName = "route_set_backend_tls_server_name", intent.ServerName
	return proposalRecipe{
		op: op, edit: adminapi.ProposalEdit{Resource: id, Field: "backend_tls.server_name", Before: policy.ServerName, After: intent.ServerName},
		consumer: []adminapi.ProposalRouteConsumer{{RouteID: id, Listen: op.Listen, ServerNames: op.ServerNames, Match: op.MatchType, Path: op.Path}},
		verify:   "Confirm the intended name and address with the backend owner. This preview does not contact the backend. After separate publication, send a fresh request and confirm the same route, verified handshake, expected responder and application response. Check the control route independently.",
	}, nil
}

func proposalBackendTLSCurrent(live server.LiveSnapshot, id string) bool {
	i, j, ok := proposalRouteIndex(live.EffectiveConfig, id)
	if !ok || live.BackendTLSMatches == nil {
		return false
	}
	policy := live.EffectiveConfig.Servers[i].Locations[j].BackendTLS
	if policy == nil {
		return false
	}
	resolved, err := backendtls.Resolve(policy.Options(), "")
	return err == nil && resolved != nil &&
		live.BackendTLSMatches(id, resolved.Fingerprint(), resolved.ClientConfig().RootCAs)
}

func (s *Server) deriveTargetProposal(source *config.Config, live server.LiveSnapshot, f adminapi.Diagnosis, intent adminapi.ProposalIntent) (proposalRecipe, *adminapi.Error) {
	simulation, _ := s.simulateServing(live, f.Scope)
	id := proposalEvidenceRoute(f)
	if id == "" || simulation.Selected == nil || simulation.Selected.Action != "proxy" ||
		simulation.Location == nil || routeID(simulation.Location) != id || simulation.Location.GRPC ||
		simulation.TargetRedacted {
		return proposalIneligible("The observed request does not match one stable, unambiguous HTTP proxy route. Inspect the route and run Diagnose again.")
	}
	op, ok := proposalRouteOperation(source, id)
	if !ok {
		return proposalIneligible("The stable route does not resolve to a unique native selector. Inspect the source route before reviewing.")
	}
	i, j, _ := proposalRouteIndex(source, id)
	sourceServer, sourceRoute := &source.Servers[i], &source.Servers[i].Locations[j]
	old := sourceRoute.ProxyPass
	u, err := url.Parse(old)
	if err != nil || !proposalText(old, 1024) || u.User != nil || u.Host == "" || u.ForceQuery ||
		u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || u.Path != "" ||
		(u.Scheme != "http" && u.Scheme != "https") || old != simulation.Location.ProxyPass {
		return proposalIneligible("The current target is not a disclosed literal HTTP(S) origin. Use native Routes and inspect its effective target.")
	}
	dest, ok := uniqueUpstreamIndex(live.EffectiveConfig, intent.Pool)
	if !ok {
		return proposalIneligible("The intended pool is not uniquely configured. Inspect the upstream inventory.")
	}
	previousPool := config.ResolveLocationUpstreamName(live.EffectiveConfig, *simulation.Location)
	var oldTLS *config.BackendTLSConfig
	if oldIndex, found := uniqueUpstreamIndex(live.EffectiveConfig, previousPool); found {
		oldTLS = live.EffectiveConfig.Upstreams[oldIndex].BackendTLS
	}
	if !backendTLSConfigsEqual(oldTLS, live.EffectiveConfig.Upstreams[dest].BackendTLS) {
		return proposalIneligible("The destination has different upstream TLS trust settings. Use native configuration review.")
	}
	target := u.Scheme + "://" + intent.Pool
	if f.Scope.IntendedTarget != intent.Pool && f.Scope.IntendedTarget != target {
		return proposalIneligible("The diagnosed target scheme differs from the route's existing scheme. Use native review for a protocol change.")
	}
	if old == target {
		return proposalIneligible("The route already names that pool. Run Diagnose with the intended pool.")
	}
	op.Op, op.Target = "route_set_target", target
	return proposalRecipe{
		op: op, edit: adminapi.ProposalEdit{Resource: id, Field: "proxy_pass", Before: old, After: target},
		targetPool: &adminapi.DiagnoseRequest{Question: adminapi.DiagnosisQuestionUpstream, Pool: intent.Pool, PoolScheme: u.Scheme, Target: &f.Target},
		verify:     "After separate publication, confirm the serving revision, send one operator-authorized request with a unique ID, and confirm the same route, intended pool, observed responder, status and expected endpoint marker. Check the control route independently.",
		warning:    routeRetargetWarning(locationLabel(sourceRoute), serverPreviewKey(*sourceServer)),
	}, nil
}

func deriveHealthProposal(source, effective *config.Config, f adminapi.Diagnosis, intent adminapi.ProposalIntent) (proposalRecipe, *adminapi.Error) {
	pool := f.Scope.Pool
	i, found := uniqueUpstreamIndex(source, pool)
	j, current := uniqueUpstreamIndex(effective, pool)
	if !found || !current {
		return proposalIneligible("The upstream does not resolve uniquely in source and serving configuration. Inspect the upstream inventory.")
	}
	hc, serving := source.Upstreams[i].HealthCheck, effective.Upstreams[j].HealthCheck
	if hc == nil || !hc.Enabled || hc.Type != "http" || serving == nil || serving.Path != hc.Path ||
		!proposalPathLiteral(hc.Path) || hc.Path == intent.ReadinessPath {
		return proposalIneligible("The existing HTTP probe path is not a different disclosed literal path. Inspect the owning service's health-check settings.")
	}
	// Headers are preserved by the native operation when omitted. A body
	// matcher has no equivalent preservation field and may be sensitive.
	if hc.ExpectBody != "" || hc.Service != "" || hc.Host != "" && !proposalText(hc.Host, 261) {
		return proposalIneligible("The native operation cannot export the preserved health policy safely. Review the path in the owning source instead.")
	}
	memberMatches := 0
	for _, backend := range effective.Upstreams[j].Servers {
		if upstream.ServerLabel(backend.Address, f.Scope.PoolScheme) == intent.Member {
			memberMatches++
		}
	}
	if memberMatches != 1 {
		return proposalIneligible("The failed probe cannot be bound to one configured member. Inspect the serving pool membership.")
	}
	consumers, ok := proposalPoolConsumers(effective, pool)
	sourceConsumers, sourceOK := proposalPoolConsumers(source, pool)
	if !ok || !sourceOK || len(consumers) == 0 || !reflect.DeepEqual(consumers, sourceConsumers) {
		return proposalIneligible("The pool's complete route consumer list cannot be disclosed within the preview bound. Inspect the upstream and resource consumers in native configuration review.")
	}
	op := patchRequest{Op: "upstream_set_health_check", Upstream: pool, HealthCheck: &upstreamHealthCheck{
		Enabled: true, Type: "http", Path: intent.ReadinessPath, Host: hc.Host,
		Interval: time.Duration(hc.Interval).String(), Timeout: time.Duration(hc.Timeout).String(),
		HealthyThreshold: hc.HealthyThreshold, UnhealthyThreshold: hc.UnhealthyThreshold, ExpectStatus: hc.ExpectStatus,
	}}
	return proposalRecipe{
		op: op, edit: adminapi.ProposalEdit{Resource: pool, Field: "health_check.path", Before: hc.Path, After: intent.ReadinessPath},
		consumer: consumers,
		verify:   "Have the service owner confirm the replacement path and expected status. After publication, wait for scheduled direct passes at the new path to meet the unchanged threshold in the new generation, confirm the member is eligible, and check the control pool. Confirm a fresh responder separately if claiming restored traffic.",
	}, nil
}

func proposalPoolConsumers(cfg *config.Config, pool string) ([]adminapi.ProposalRouteConsumer, bool) {
	var consumers []adminapi.ProposalRouteConsumer
	for i, srv := range cfg.Servers {
		for j, loc := range srv.Locations {
			if config.ResolveLocationUpstreamName(cfg, loc) != pool {
				continue
			}
			id := routeID(&loc)
			if len(consumers) == maxProposalConsumers || !proposalText(srv.Listen, 261) ||
				!proposalText(loc.Match.Type, 32) || !proposalText(loc.Match.Path, 2048) ||
				!proposalServerNamesDisclosable(srv.ServerNames) || id != "" && !proposalText(id, 64) {
				return nil, false
			}
			if id == "" {
				si, li, err := findLocationIndex(cfg, routeTarget{
					Listen: srv.Listen, ServerNames: srv.ServerNames, MatchType: loc.Match.Type, Path: loc.Match.Path,
				})
				if err != nil || si != i || li != j {
					return nil, false
				}
			} else if si, li, ok := proposalRouteIndex(cfg, id); !ok || si != i || li != j {
				return nil, false
			}
			consumers = append(consumers, adminapi.ProposalRouteConsumer{
				RouteID: id, Listen: srv.Listen, ServerNames: append([]string{}, srv.ServerNames...),
				Match: loc.Match.Type, Path: loc.Match.Path,
			})
		}
	}
	raw, err := json.Marshal(consumers)
	return consumers, err == nil && len(raw) <= proposalDisclosureBytes
}

func (s *Server) deriveRateProposal(state MutationBaseline, live server.LiveSnapshot, f adminapi.Diagnosis, intent adminapi.ProposalIntent) (proposalRecipe, *adminapi.Error) {
	simulation, _ := s.simulateServing(live, f.Scope)
	id := proposalEvidenceRoute(f)
	if id == "" || simulation.Location == nil || routeID(simulation.Location) != id {
		return proposalIneligible("The recorded limiter does not identify the same stable route as the serving selection. Inspect the exact request and Diagnose again.")
	}
	op, ok := proposalRouteOperation(state.Config, id)
	if !ok {
		return proposalIneligible("The rate decision's route has no unambiguous source selector. Inspect native Routes.")
	}
	i, j, _ := proposalRouteIndex(state.Config, id)
	policy := state.Config.Servers[i].Locations[j].RateLimit
	if policy == nil || !policy.Enabled || policy.Rate <= intent.Rate || !proposalText(policy.Key, 261) ||
		!reflect.DeepEqual(policy, simulation.Location.RateLimit) {
		return proposalIneligible("The intended rate must be a positive decrease to the route's matching configured and effective local rate policy.")
	}
	explicit, err := proposalExplicitRouteRate(state.Raw, id)
	if err != nil || !explicit {
		return proposalIneligible("The source must explicitly set enabled, burst and key for this route. Inspect its authoritative rate-limit block.")
	}
	op.Op = "route_set_rate_limit"
	op.RateLimit = &rateLimitPatch{Enabled: new(true), Rate: &intent.Rate, Burst: &policy.Burst, Key: &policy.Key}
	return proposalRecipe{
		op: op, edit: adminapi.ProposalEdit{Resource: id, Field: "rate_limit.rate", Before: strconv.Itoa(policy.Rate) + "/s", After: strconv.Itoa(intent.Rate) + "/s"},
		verify: "The lower sustained rate can increase local refusals. After publication, confirm the effective rate and use a small predeclared request sequence with unique IDs to verify actual local allow/refuse decisions. Check the control route and stop on any unexpected result.",
	}, nil
}

func proposalIneligible(message string) (proposalRecipe, *adminapi.Error) {
	return proposalRecipe{}, adminapi.Errorf(adminapi.CodeInvalidRequest, "%s", message)
}

func proposalEvidenceRoute(f adminapi.Diagnosis) string {
	for _, event := range f.Evidence {
		if event.Source == "access_log.tail" && event.RequestID == f.Scope.RequestID && event.RouteID != "" &&
			event.Generation == f.Target.Generation {
			return event.RouteID
		}
	}
	return ""
}
