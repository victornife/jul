// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"jul/internal/cache"
	"jul/internal/cachemeta"
	"jul/internal/config"
	"jul/internal/lifecycle"
	"jul/internal/rbac"
)

// (helpers: sortedKeys, durStr, sizeStr, orNone and the
// diffLocations / diffUpstreams / diffGlobal* comparators live in
// diff_helpers.go.)

// CacheCutoverPlan summarizes the cache cutover posture and invalidation
// impact of a configuration change (#624 / CACHE-OPS-04).
type CacheCutoverPlan = cachemeta.CutoverPlan

// ConfigDiff is a structured before/after report for the Console v2 diff view.
type ConfigDiff struct {
	Summary       string              `json:"summary"`
	Affected      []string            `json:"affected,omitempty"`
	Warnings      []string            `json:"warnings,omitempty"`
	Additions     []DiffEntry         `json:"additions,omitempty"`
	Removals      []DiffEntry         `json:"removals,omitempty"`
	Modifications []DiffEntry         `json:"modifications,omitempty"`
	Sharing       *SharingPlanReport  `json:"sharing,omitempty"`
	CacheCutover  *CacheCutoverPlan   `json:"cache_cutover,omitempty"`
	Explanations  []ConfigExplanation `json:"explanations,omitempty"`

	// coveredPaths tracks which lifecycle registry paths have already been
	// represented by the high-level comparators. The registry-driven
	// completeness pass uses this to avoid duplicate entries while still
	// reporting any registered field the comparators missed.
	coveredPaths map[string]bool
}

// ConfigExplanation describes a material consequence without duplicating
// validation or lifecycle decisions. Evidence is limited to the candidate
// configuration and existing server-owned assessments.
type ConfigExplanation struct {
	Code           string                        `json:"code"`
	Kind           string                        `json:"kind"`
	Scope          string                        `json:"scope"`
	EvidenceSource string                        `json:"evidence_source"`
	EvidenceState  string                        `json:"evidence_state"`
	Message        string                        `json:"message"`
	NextAction     string                        `json:"next_action,omitempty"`
	Documentation  string                        `json:"documentation,omitempty"`
	RouteGroups    []ConfigExplanationRouteGroup `json:"route_groups,omitempty"`
}

type ConfigExplanationRouteGroup struct {
	Label  string   `json:"label"`
	Routes []string `json:"routes"`
}

const maxConfigExplanations = 64

func (d *ConfigDiff) explain(entry ConfigExplanation) {
	for _, current := range d.Explanations {
		if current.Code == entry.Code && current.Scope == entry.Scope {
			return
		}
	}
	d.Explanations = append(d.Explanations, entry)
}

func candidateExplanation(code, kind, scope, message, nextAction, documentation string) ConfigExplanation {
	return ConfigExplanation{
		Code:           code,
		Kind:           kind,
		Scope:          scope,
		EvidenceSource: "candidate_configuration",
		EvidenceState:  "candidate_only",
		Message:        message,
		NextAction:     nextAction,
		Documentation:  documentation,
	}
}

func finalizeExplanations(entries []ConfigExplanation) []ConfigExplanation {
	if len(entries) == 0 {
		return nil
	}
	kindOrder := map[string]int{
		"critical":    0,
		"warning":     1,
		"tradeoff":    2,
		"information": 3,
	}
	sort.Slice(entries, func(i, j int) bool {
		left, leftOK := kindOrder[entries[i].Kind]
		right, rightOK := kindOrder[entries[j].Kind]
		if !leftOK {
			left = len(kindOrder)
		}
		if !rightOK {
			right = len(kindOrder)
		}
		if left != right {
			return left < right
		}
		if entries[i].Code != entries[j].Code {
			return entries[i].Code < entries[j].Code
		}
		return entries[i].Scope < entries[j].Scope
	})
	if len(entries) <= maxConfigExplanations {
		return entries
	}
	omitted := len(entries) - maxConfigExplanations + 1
	out := append([]ConfigExplanation(nil), entries[:maxConfigExplanations-1]...)
	out = append(out, ConfigExplanation{
		Code:           "catalogue.scope_summarized",
		Kind:           "information",
		Scope:          "configuration",
		EvidenceSource: "candidate_configuration",
		EvidenceState:  "candidate_only",
		Message:        fmt.Sprintf("%d additional consequence entries are summarized; review the full diff and affected settings.", omitted),
		NextAction:     "Review the complete configuration diff before applying.",
	})
	return out
}

// DiffEntry is one change entry in a structured diff.
type DiffEntry struct {
	Kind   string `json:"kind"`
	Name   string `json:"name,omitempty"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
	Detail string `json:"detail,omitempty"`
	// LifecycleClass is the lifecycle classification of the changed field
	// (hot_reload / restart_required / new_listener_only), when known.
	LifecycleClass string `json:"lifecycle_class,omitempty"`
}

func (d *ConfigDiff) add(e DiffEntry, a string) {
	d.Additions = append(d.Additions, e)
	d.Affected = append(d.Affected, a)
}
func (d *ConfigDiff) del(e DiffEntry, a string) {
	d.Removals = append(d.Removals, e)
	d.Affected = append(d.Affected, a)
}
func (d *ConfigDiff) mod(e DiffEntry, a string) {
	d.Modifications = append(d.Modifications, e)
	d.Affected = append(d.Affected, a)
}
func (d *ConfigDiff) warn(f string, a ...any) { d.Warnings = append(d.Warnings, fmt.Sprintf(f, a...)) }

// cover marks a lifecycle registry path as already represented by a
// high-level comparator. The registry-driven completeness pass skips covered
// paths so it does not double-report changes.
func (d *ConfigDiff) cover(path string) {
	if d.coveredPaths == nil {
		d.coveredPaths = make(map[string]bool)
	}
	d.coveredPaths[path] = true
	// Some high-level comparators intentionally summarize an entire subtree
	// (for example servers.*.tls). Mark every canonical registry descendant as
	// covered too, otherwise the completeness pass emits duplicate leaf rows.
	prefix := path + "."
	for _, entry := range lifecycle.Registry {
		if strings.HasPrefix(entry.Path, prefix) {
			d.coveredPaths[entry.Path] = true
		}
	}
}

// DiffConfigs is the exported form of diffConfigs, for composition-root
// callers outside this package (e.g. the adopt-external preview, ADR 0019
// §14.1) that need the same diff the Console and every other preview path
// already produce.
func DiffConfigs(before, after *config.Config) ConfigDiff {
	return diffConfigs(before, after)
}

// diffConfigs produces a human-auditable diff between the current running
// configuration and a draft candidate, explaining operational consequences
// across servers, locations/routes (action, target, auth, cache, compression,
// rate limit, timeouts), TLS/ACME/mTLS, upstream pools (targets, retries), and
// global cache/compression/rate-limit settings.
//
// The high-level comparators provide operational wording and warnings. They
// are followed by a registry-driven completeness pass over lifecycle.Registry:
// any registered field that changed and was not already represented by the
// comparators is emitted as a structured entry with its class and reason. This
// makes the diff complete by construction with respect to the registry.
func diffConfigs(before, after *config.Config, cutoverModes ...string) ConfigDiff {
	var d ConfigDiff
	if before == nil || after == nil {
		d.Summary = "Unable to diff — one of the configurations is unavailable."
		return d
	}
	diffServers(before, after, &d)
	diffUpstreams(before, after, &d)
	diffGlobalCache(before, after, &d)
	diffGlobalCompression(before, after, &d)
	diffGlobalRateLimit(before, after, &d)
	diffDownloadPacing(before, after, &d)
	diffUploadPacing(before, after, &d)
	diffQuotaPolicies(before, after, &d)
	diffAgentTraffic(before, after, &d)
	diffGlobalWAF(before, after, &d)
	diffGlobalTracing(before, after, &d)
	diffGlobalPlugins(before, after, &d)
	diffStreams(before, after, &d)
	diffSecretRefs(before, after, &d)
	diffGlobalSettings(before, after, &d)
	diffGlobalEgress(before, after, &d)
	diffGlobalAdmin(before, after, &d)
	diffGlobalRBAC(before, after, &d)
	diffGlobalMetrics(before, after, &d)

	// Registry-driven completeness pass. Any registered path that differs and
	// was not covered by the high-level comparators is reported here, so the
	// diff cannot silently miss a field that the lifecycle registry classifies.
	diffLifecycleCompleteness(before, after, &d)
	mode := ""
	if len(cutoverModes) > 0 {
		mode = cutoverModes[0]
	}
	diffCacheCutoverPlan(before, after, &d, mode)

	if len(d.Affected) == 0 {
		d.Summary = "No structural changes detected between the current configuration and the draft."
	} else {
		d.Summary = fmt.Sprintf("This change affects %d items: %d additions, %d removals, %d modifications.",
			len(d.Affected), len(d.Additions), len(d.Removals), len(d.Modifications))
	}
	d.Explanations = finalizeExplanations(d.Explanations)
	return d
}

// diffLifecycleCompleteness adds DiffEntry records for any lifecycle-registry
// path that changed but was not already covered by the high-level comparators.
func diffLifecycleCompleteness(before, after *config.Config, d *ConfigDiff) {
	for _, ch := range lifecycle.DiffConfig(before, after) {
		if d.coveredPaths[ch.Path] {
			continue
		}
		affected := "lifecycle " + ch.Path
		detail := "Change " + ch.Path
		if ch.Reason != "" {
			detail += " — " + ch.Reason
		}
		switch {
		case ch.Reserved:
			d.warn("%s is reserved and rejected by configuration validation; the change cannot be saved.", ch.Path)
		case ch.Ignored:
			d.warn("%s is no longer read by any runtime component; the change is saved but has no runtime effect.", ch.Path)
		case ch.Class == lifecycle.RestartRequiredClass:
			d.warn("%s is restart-required; the change is saved but will not take effect until the process restarts.", ch.Path)
		}
		d.mod(DiffEntry{
			Kind:           string(ch.Subsystem),
			Name:           ch.Path,
			Detail:         detail,
			LifecycleClass: ch.Class.String(),
		}, affected)
	}
}

func diffCacheCutoverPlan(before, after *config.Config, d *ConfigDiff, override string, modules ...cache.CutoverModuleIdentities) {
	if !before.Cache.Enabled && !after.Cache.Enabled {
		return
	}
	if !after.Cache.Enabled {
		return
	}
	allSels := cache.DeriveRouteCutoverSelectorsForPolicy(before, after, "all_cached", modules...)
	if len(allSels) == 0 {
		return
	}
	invSels := cache.DeriveRouteCutoverSelectorsForPolicy(before, after, override, modules...)
	defaultPolicy := "retain"
	if strings.EqualFold(strings.TrimSpace(after.Cache.ReloadPolicy), "invalidate") {
		defaultPolicy = "invalidate"
	}
	if override != "" {
		defaultPolicy = override
	}
	seenInvLabel := make(map[string]struct{}, len(invSels))
	var invLabels []string
	broadened := false
	for _, sel := range invSels {
		lbl := formatCutoverSelector(sel)
		if _, exists := seenInvLabel[lbl]; !exists {
			seenInvLabel[lbl] = struct{}{}
			invLabels = append(invLabels, lbl)
		}
		if sel.Kind == cache.SelectorHost || sel.Kind == cache.SelectorAll {
			broadened = true
		}
	}
	seenRetLabel := make(map[string]struct{}, len(allSels))
	var retLabels []string
	for _, sel := range allSels {
		if cutoverSelectorCoveredByInvalidated(sel, invSels) {
			continue
		}
		lbl := formatCutoverSelector(sel)
		if _, exists := seenRetLabel[lbl]; !exists {
			seenRetLabel[lbl] = struct{}{}
			retLabels = append(retLabels, lbl)
		}
	}
	restartReq := false
	for _, ch := range lifecycle.DiffConfig(before, after) {
		if ch.Class == lifecycle.RestartRequiredClass {
			restartReq = true
			break
		}
	}
	disposition := "retain"
	if restartReq {
		disposition = "stage_for_restart"
	} else if len(invLabels) > 0 {
		disposition = "invalidate_on_publish"
	}
	d.CacheCutover = &CacheCutoverPlan{
		DefaultPolicy:        defaultPolicy,
		InvalidatedScopes:    invLabels,
		RetainedScopes:       retLabels,
		BroadenedToHostOrAll: broadened,
		Disposition:          disposition,
	}
	if restartReq {
		if len(invLabels) > 0 {
			d.warn("Cache cutover (stage_for_restart): candidate includes restart-required changes; route/backend cutover for %s is staged for restart rather than live publish.", strings.Join(invLabels, ", "))
		}
		return
	}
	if len(invLabels) > 0 {
		scopeList := strings.Join(invLabels, ", ")
		if broadened {
			d.warn("Cache cutover (reload_policy = invalidate): publishing this change will invalidate cached entries for %s (broadened to host/node scope) and fence pre-cutover fills.", scopeList)
		} else {
			d.warn("Cache cutover (reload_policy = invalidate): publishing this change will invalidate cached entries for %s and fence pre-cutover fills while unrelated routes remain warm.", scopeList)
		}
	}
	if len(retLabels) > 0 {
		d.warn("Cache cutover (reload_policy = retain): existing cached entries for %s remain eligible until expiry or explicit purge (set reload_policy = \"invalidate\" to evict on cutover).", strings.Join(retLabels, ", "))
	}
}

func cutoverSelectorCoveredByInvalidated(sel cache.NormalizedSelector, invSels []cache.NormalizedSelector) bool {
	for _, inv := range invSels {
		if inv.Digest() == sel.Digest() {
			return true
		}
	}
	return false
}

func formatCutoverSelector(sel cache.NormalizedSelector) string {
	switch sel.Kind {
	case cache.SelectorAll:
		return "all (entire node cache)"
	case cache.SelectorHost:
		return "host " + sel.Host
	case cache.SelectorPrefix:
		return fmt.Sprintf("prefix %s%s", sel.Host, sel.Prefix)
	default:
		return fmt.Sprintf("exact %s%s", sel.Host, sel.Pattern)
	}
}

func diffServers(before, after *config.Config, d *ConfigDiff) {
	oldOrder := make([]string, len(before.Servers))
	newOrder := make([]string, len(after.Servers))
	beforeByIdentity := make(map[string][]int)
	for i, server := range before.Servers {
		oldOrder[i] = serverOrderIdentity(server)
		beforeByIdentity[oldOrder[i]] = append(beforeByIdentity[oldOrder[i]], i)
	}
	for i, server := range after.Servers {
		newOrder[i] = serverOrderIdentity(server)
	}
	if relativeOrderChanged(oldOrder, newOrder) {
		d.mod(DiffEntry{Kind: "server", Detail: "Change server block order"}, "server order")
	}

	matchedBefore := make([]bool, len(before.Servers))
	matchedAfter := make([]int, len(after.Servers))
	for i := range matchedAfter {
		matchedAfter[i] = -1
	}
	for i, identity := range newOrder {
		if matches := beforeByIdentity[identity]; len(matches) > 0 {
			matchedAfter[i] = matches[0]
			matchedBefore[matches[0]] = true
			beforeByIdentity[identity] = matches[1:]
		}
	}
	for i, server := range after.Servers {
		if matchedAfter[i] >= 0 {
			continue
		}
		for j, old := range before.Servers {
			if !matchedBefore[j] && serverPreviewKey(old) == serverPreviewKey(server) {
				matchedAfter[i] = j
				matchedBefore[j] = true
				break
			}
		}
	}

	firstBefore := make(map[string]int)
	for i, server := range before.Servers {
		if _, ok := firstBefore[server.Listen]; !ok {
			firstBefore[server.Listen] = i
		}
	}
	seenAfter := make(map[string]bool)
	for i, server := range after.Servers {
		if seenAfter[server.Listen] {
			continue
		}
		seenAfter[server.Listen] = true
		if oldIndex, ok := firstBefore[server.Listen]; ok && matchedAfter[i] != oldIndex {
			diffServerTimeouts(server.Listen, serverWrapper{ServerConfig: &before.Servers[oldIndex]}, serverWrapper{ServerConfig: &after.Servers[i]}, d)
		}
	}

	for i := range after.Servers {
		srv := serverWrapper{ServerConfig: &after.Servers[i]}
		name := serverPreviewKey(*srv.ServerConfig)
		if matchedAfter[i] < 0 {
			d.add(DiffEntry{Kind: "server", Name: name, After: fmt.Sprintf("listen=%s, %d locations", srv.Listen, len(srv.Locations)), Detail: "Add server block for " + name}, "server "+name)
			continue
		}
		b := serverWrapper{ServerConfig: &before.Servers[matchedAfter[i]]}
		if relativeOrderChanged(locationOrder(b.Locations), locationOrder(srv.Locations)) {
			d.mod(DiffEntry{Kind: "location", Detail: "Change route order on a server block"}, "route order")
		}
		if srv.Listen != b.Listen {
			d.mod(DiffEntry{Kind: "server", Name: name, Before: b.Listen, After: srv.Listen, Detail: "Change " + name + " listen address"}, "server "+name+" listen")
			d.warn("Changing the listen address on %s may break clients bound to the old address.", name)
		}
		d.cover("servers.*.listen")
		diffServerNames(name, b, srv, d)
		diffServerTimeouts(name, b, srv, d)
		diffServerBodyLimit(name, b, srv, d)
		diffClientAddressPolicy(name, b.ServerConfig, srv.ServerConfig, d)
		diffServerTLS(name, b.TLS, srv.TLS, d)
		if !slices.Equal(b.Plugins, srv.Plugins) {
			d.mod(DiffEntry{Kind: "plugin", Name: name, Detail: "Change plugin order or membership on " + name}, "server "+name+" plugin order")
		}
		diffLocations(name, b.Locations, srv.Locations, before.WAF, after.WAF, before, after, d)
	}
	for i, srv := range before.Servers {
		if !matchedBefore[i] {
			name := serverPreviewKey(srv)
			d.del(DiffEntry{Kind: "server", Name: name, Before: fmt.Sprintf("listen=%s, %d locations", srv.Listen, len(srv.Locations)), Detail: "Remove server block " + name}, "server "+name)
			d.warn("Removing server block %s may change traffic served on %s.", name, srv.Listen)
		}
	}
}

// diffServerNames reports host-name changes for paired server blocks.
func diffServerNames(name string, b, a serverWrapper, d *ConfigDiff) {
	if serverNamesEqual(b.ServerNames, a.ServerNames) {
		d.cover("servers.*.server_names")
		return
	}
	d.mod(DiffEntry{Kind: "server", Name: name, Before: hostNamesLabel(b.ServerNames), After: hostNamesLabel(a.ServerNames), Detail: "Change host names for " + name}, "server "+name+" host names")
	d.warn("Changing the host names on %s alters which requests (Host/SNI) this virtual host serves.", name)
	d.cover("servers.*.server_names")
}

// serverNamesEqual reports order-independent set equality of two server_names
// lists (so reordering host names is not flagged as a change).
func serverNamesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	counts := make(map[string]int, len(a))
	for _, s := range a {
		counts[s]++
	}
	for _, s := range b {
		counts[s]--
		if counts[s] < 0 {
			return false
		}
	}
	return true
}

// hostNamesLabel renders a server_names list for a diff entry, or "(any host)"
// for the catch-all block with no names.
func hostNamesLabel(names []string) string {
	if len(names) == 0 {
		return "(any host)"
	}
	return strings.Join(names, ", ")
}

func diffServerTimeouts(name string, b, a serverWrapper, d *ConfigDiff) {
	type pair struct {
		label string
		b, a  config.Duration
	}
	for _, p := range []pair{
		{"read timeout", b.ReadTimeout, a.ReadTimeout},
		{"read header timeout", b.ReadHeaderTimeout, a.ReadHeaderTimeout},
		{"write timeout", b.WriteTimeout, a.WriteTimeout},
		{"idle timeout", b.IdleTimeout, a.IdleTimeout},
	} {
		if p.b != p.a {
			d.mod(DiffEntry{Kind: "timeouts", Name: name, Before: durStr(p.b), After: durStr(p.a), Detail: fmt.Sprintf("Change %s %s", name, p.label)}, fmt.Sprintf("server %s %s", name, p.label))
			if time.Duration(p.a) == 0 && time.Duration(p.b) != 0 {
				d.warn("Clearing the %s on %s removes a safety bound and may let slow clients or backends hold connections open.", p.label, name)
			}
		}
	}
	d.cover("servers.*.read_timeout")
	d.cover("servers.*.read_header_timeout")
	d.cover("servers.*.write_timeout")
	d.cover("servers.*.idle_timeout")
}

func diffServerBodyLimit(name string, b, a serverWrapper, d *ConfigDiff) {
	if b.ClientMaxBodySize != a.ClientMaxBodySize {
		d.mod(DiffEntry{Kind: "timeouts", Name: name, Before: sizeStr(b.ClientMaxBodySize), After: sizeStr(a.ClientMaxBodySize), Detail: "Change " + name + " request body size limit"}, "server "+name+" body limit")
		if a.ClientMaxBodySize.Bytes() == 0 && b.ClientMaxBodySize.Bytes() != 0 {
			d.warn("Removing the request body size limit on %s allows arbitrarily large uploads.", name)
		}
	}
	d.cover("servers.*.client_max_body_size")
}

func diffServerTLS(name string, b, a *config.TLSConfig, d *ConfigDiff) {
	defer d.cover("servers.*.tls")
	bOn, aOn := b != nil && b.Enabled, a != nil && a.Enabled
	if bOn != aOn {
		action := "Enable"
		if !aOn {
			action = "Disable"
		}
		d.mod(DiffEntry{Kind: "tls", Name: name, Detail: fmt.Sprintf("%s TLS for %s", action, name)}, "server "+name+" TLS")
		if action == "Disable" {
			d.warn("Disabling TLS on %s will expose traffic in plaintext.", name)
			d.explain(candidateExplanation(
				"tls.inbound_weakened",
				"critical",
				name,
				"Disabling inbound TLS exposes traffic on this listener in plaintext.",
				"Confirm the listener is not reachable over an untrusted network and that plaintext is intentional.",
				"docs/mtls.md",
			))
		} else {
			d.explain(candidateExplanation(
				"tls.certificate_prerequisite",
				"tradeoff",
				name,
				"Inbound TLS requires usable certificate/key material and client trust in the presented identity. Candidate validation does not establish external reachability or client acceptance.",
				"Verify the deployed certificate chain and names from the intended client networks.",
				"docs/mtls.md",
			))
		}
		return
	}
	if !aOn {
		return
	}
	if b.Cert != a.Cert || b.Key != a.Key {
		d.mod(DiffEntry{Kind: "tls", Name: name, Detail: "Change TLS certificate/key for " + name}, "server "+name+" TLS cert")
		d.explain(candidateExplanation(
			"tls.certificate_prerequisite",
			"tradeoff",
			name,
			"Certificate configuration changes are validated against the candidate, but this preview does not prove that clients will reach the listener or accept the presented identity.",
			"Verify the deployed certificate chain and names from the intended client networks.",
			"docs/mtls.md",
		))
	}
	if !strings.EqualFold(b.MinVersion, a.MinVersion) {
		d.mod(DiffEntry{Kind: "tls", Name: name, Before: orNone(b.MinVersion), After: orNone(a.MinVersion), Detail: "Change TLS minimum version for " + name}, "server "+name+" TLS min version")
		if a.MinVersion == "1.2" && b.MinVersion == "1.3" {
			d.warn("Lowering the TLS minimum version on %s to 1.2 weakens transport security.", name)
			d.explain(candidateExplanation(
				"tls.inbound_weakened",
				"warning",
				name,
				"Lowering the inbound TLS minimum admits older protocol versions and weakens the listener's transport policy.",
				"Keep the stronger minimum unless compatibility evidence requires the downgrade.",
				"docs/mtls.md",
			))
		}
	}
	diffACME(name, b.ACME, a.ACME, d)
	diffMTLS(name, b.ClientAuth, a.ClientAuth, d)
}

func diffACME(name string, b, a *config.ACMEConfig, d *ConfigDiff) {
	bOn, aOn := b != nil && b.Enabled, a != nil && a.Enabled
	if bOn != aOn {
		action := "Enable"
		if !aOn {
			action = "Disable"
		}
		d.mod(DiffEntry{Kind: "acme", Name: name, Detail: fmt.Sprintf("%s automatic HTTPS (ACME) for %s", action, name)}, "server "+name+" ACME")
		if action == "Disable" {
			d.warn("Disabling ACME on %s stops automatic certificate renewal; certificates may expire.", name)
		}
		return
	}
	if !aOn {
		return
	}
	if !strings.EqualFold(b.CA, a.CA) {
		d.mod(DiffEntry{Kind: "acme", Name: name, Before: orNone(b.CA), After: orNone(a.CA), Detail: "Change ACME directory (CA) for " + name}, "server "+name+" ACME CA")
	}
	if !strings.EqualFold(b.Challenge, a.Challenge) {
		d.mod(DiffEntry{Kind: "acme", Name: name, Before: orNone(b.Challenge), After: orNone(a.Challenge), Detail: "Change ACME challenge type for " + name}, "server "+name+" ACME challenge")
	}
	if !slices.Equal(b.Domains, a.Domains) {
		d.mod(DiffEntry{Kind: "acme", Name: name, Detail: "Change ACME certificate names for " + name}, "server "+name+" ACME names")
	}
	if b.DNSProvider != a.DNSProvider || !reflect.DeepEqual(b.RFC2136, a.RFC2136) {
		d.mod(DiffEntry{Kind: "acme", Name: name, Detail: "Change DNS-01 provider settings or credential reference for " + name}, "server "+name+" ACME DNS provider")
	}
}

func diffMTLS(name string, b, a *config.ClientAuthConfig, d *ConfigDiff) {
	bOn, aOn := b.Active(), a.Active()
	if bOn != aOn {
		action := "Enable"
		if !aOn {
			action = "Disable"
		}
		d.mod(DiffEntry{Kind: "mtls", Name: name, Detail: fmt.Sprintf("%s mutual TLS (client certificates) for %s", action, name)}, "server "+name+" mTLS")
		if action == "Disable" {
			d.warn("Disabling mutual TLS on %s removes client-certificate authentication.", name)
			d.explain(candidateExplanation(
				"tls.mtls_weakened",
				"critical",
				name,
				"Disabling mutual TLS removes client-certificate authentication on this listener.",
				"Confirm that another intended authorization layer protects the service, or that public access is deliberate.",
				"docs/mtls.md",
			))
		}
		d.warn(mtlsBindTimeWarn, name)
		d.explain(candidateExplanation(
			"tls.mtls_handshake_boundary",
			"information",
			name,
			"Mutual-TLS policy changes govern new handshakes; already established connections retain the identity accepted when they connected.",
			"Account for reconnects when coordinating a client-certificate policy change.",
			"docs/mtls.md",
		))
		return
	}
	if !aOn {
		return
	}
	changed := false
	if !strings.EqualFold(b.Mode, a.Mode) {
		changed = true
		d.mod(DiffEntry{Kind: "mtls", Name: name, Before: orNone(b.Mode), After: orNone(a.Mode), Detail: "Change mutual TLS mode for " + name}, "server "+name+" mTLS mode")
		if strings.EqualFold(a.Mode, "request") && strings.EqualFold(b.Mode, "require") {
			d.warn("Relaxing mTLS on %s from require to request admits connections without a client certificate.", name)
			d.explain(candidateExplanation(
				"tls.mtls_weakened",
				"warning",
				name,
				"Changing mutual TLS from require to request admits new connections without a client certificate.",
				"Confirm the application has another authorization control for clients without certificates.",
				"docs/mtls.md",
			))
		}
	}
	if b.CAFile != a.CAFile {
		changed = true
		d.mod(DiffEntry{Kind: "mtls", Name: name, Detail: "Change mutual TLS CA bundle for " + name}, "server "+name+" mTLS ca")
	}
	if b.CRLFile != a.CRLFile {
		changed = true
		d.mod(DiffEntry{Kind: "mtls", Name: name, Detail: "Change mutual TLS revocation list (CRL) for " + name}, "server "+name+" mTLS crl")
	}
	if bf, af := strings.Join(b.VerifySAN, ","), strings.Join(a.VerifySAN, ","); bf != af {
		changed = true
		d.mod(DiffEntry{Kind: "mtls", Name: name, Before: orNone(bf), After: orNone(af), Detail: "Change mutual TLS SAN allow-list for " + name}, "server "+name+" mTLS san")
		if af != "" {
			d.warn("Changing the mTLS SAN allow-list on %s may reject client certificates that were previously accepted.", name)
		}
	}
	if changed {
		d.warn(mtlsBindTimeWarn, name)
		d.explain(candidateExplanation(
			"tls.mtls_handshake_boundary",
			"information",
			name,
			"Mutual-TLS policy changes govern new handshakes; already established connections retain the identity accepted when they connected.",
			"Account for reconnects when coordinating a client-certificate policy change.",
			"docs/mtls.md",
		))
		d.explain(candidateExplanation(
			"tls.mtls_prerequisites",
			"tradeoff",
			name,
			"Mutual-TLS policy depends on the configured CA, revocation list, and accepted client identities; this preview does not prove a client certificate will pass a live handshake.",
			"Verify client certificate chains and identities against the candidate policy.",
			"docs/mtls.md",
		))
	}
}

func diffClientAddressPolicy(name string, before, after *config.ServerConfig, d *ConfigDiff) {
	if before == nil || after == nil || reflect.DeepEqual(before.ClientAddress, after.ClientAddress) {
		return
	}
	d.explain(candidateExplanation(
		"access.trusted_forwarding_identity",
		"warning",
		name,
		"Changing client-address trust can change which forwarding headers are accepted as client identity. If the trusted ranges widen, more peers can assert that identity; CORS and VPN reachability do not provide per-application authorization.",
		"Trust only proxy ranges you control, verify their header behavior, and review the route's separate authorization owner.",
		"docs/configuration.md#client-address-and-trusted-proxies",
	))
}

// mtlsBindTimeWarn tells the operator which connections a server-level mutual
// TLS change affects: it applies to new handshakes at reload (#486), while
// connections already established keep the identity they were accepted with.
const mtlsBindTimeWarn = "Server-level mutual TLS on %s applies to new TLS handshakes as soon as the reload succeeds; connections already established keep the client certificate they were accepted with."

func (s *Server) runtimeConfigDiff(ctx context.Context, before, after, beforeEffective, afterEffective *config.Config, modules ...cache.CutoverModuleIdentities) ConfigDiff {
	diff := diffConfigsWithEffectiveCutover(before, after, beforeEffective, afterEffective, config.CacheCutoverMode(ctx), modules...)
	s.addPacingRetirementWarnings(ctx, &diff, afterEffective)
	return diff
}

func (s *Server) addPacingRetirementWarnings(ctx context.Context, diff *ConfigDiff, afterEffective *config.Config) {
	if s.deps.PacingRetiringPools == nil || afterEffective == nil {
		return
	}
	if identity, ok := rbac.IdentityFromContext(ctx); ok && !identity.Has(rbac.StatusRead) {
		return
	}
	addRetirementWarnings := func(direction string, pools map[string]config.PacingSubpoolConfig) {
		if len(pools) == 0 {
			return
		}
		for _, name := range s.deps.PacingRetiringPools(direction) {
			if _, reused := pools[name]; reused {
				diff.warn("%s pacing pool %q is still retiring. Apply or rollback cannot reuse this name until its existing work finishes. Refresh this preview before retrying.", direction, name)
			}
		}
	}
	if p := afterEffective.DownloadPacing; p != nil && p.Enabled {
		addRetirementWarnings("download", p.Subpools)
	}
	if p := afterEffective.UploadPacing; p != nil && p.Enabled {
		addRetirementWarnings("upload", p.Subpools)
	}
}

// diffConfigsWithEffectiveCutover keeps structural source diffs in unresolved
// space, but derives execution consequences from the captured serving snapshot
// and the exact resolved candidate. Resolving old source again could replace
// both sides with the new environment and hide a real backend transition.
func diffConfigsWithEffectiveCutover(before, after, beforeEffective, afterEffective *config.Config, mode string, modules ...cache.CutoverModuleIdentities) ConfigDiff {
	d := diffConfigs(before, after, mode)
	warnings := d.Warnings[:0]
	for _, warning := range d.Warnings {
		if !strings.HasPrefix(warning, "Cache cutover (") {
			warnings = append(warnings, warning)
		}
	}
	d.Warnings = warnings
	setDownloadPacingTransitionWarnings(&d, beforeEffective, afterEffective)
	d.CacheCutover = nil
	if beforeEffective != nil && afterEffective != nil {
		diffCacheCutoverPlan(beforeEffective, afterEffective, &d, mode, modules...)
		return d
	}
	if (before == nil || !before.Cache.Enabled) && (after == nil || !after.Cache.Enabled) {
		return d
	}
	policy := "retain"
	if after != nil && after.Cache.ReloadPolicy == "invalidate" {
		policy = "invalidate"
	}
	if mode != "" {
		policy = mode
	}
	d.CacheCutover = &CacheCutoverPlan{DefaultPolicy: policy, Disposition: "unavailable"}
	d.warn("Cache cutover (unavailable): the serving or candidate effective configuration is unavailable; affected cache scopes cannot be established. Refresh this preview against the live runtime before applying. No cache retention guarantee is implied.")
	return d
}
