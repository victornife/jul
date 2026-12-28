// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

// This file holds the global-config, plugin, and stream diff functions.
// Server/location/upstream diff functions and utility helpers live in
// diff_helpers.go.

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"jul/internal/config"
	"jul/internal/lifecycle"
	"jul/internal/rbac"
	"jul/internal/router"
	"jul/internal/server"
)

// diffGlobalSettings compares the [global] block. Every field here is
// hot-reloadable.
func diffGlobalSettings(before, after *config.Config, d *ConfigDiff) {
	b, a := before.Global, after.Global
	if b.LogLevel != a.LogLevel {
		d.mod(DiffEntry{Kind: "global", Name: "global", Before: orNone(b.LogLevel), After: orNone(a.LogLevel), Detail: "Change log level (hot-reloadable)"}, "global log_level")
	}
	d.cover("global.log_level")
	if b.LogFormat != a.LogFormat {
		d.mod(DiffEntry{Kind: "global", Name: "global", Before: orNone(b.LogFormat), After: orNone(a.LogFormat), Detail: "Change log format (hot-reloadable)"}, "global log_format")
	}
	d.cover("global.log_format")
	if b.WorkerThreads != a.WorkerThreads {
		d.mod(DiffEntry{Kind: "global", Name: "global", Before: orNone(b.WorkerThreads), After: orNone(a.WorkerThreads), Detail: "Change worker threads / GOMAXPROCS (hot-reloadable)"}, "global worker_threads")
	}
	d.cover("global.worker_threads")
	if b.ShutdownTimeout != a.ShutdownTimeout {
		d.mod(DiffEntry{Kind: "global", Name: "global", Before: durStr(b.ShutdownTimeout), After: durStr(a.ShutdownTimeout), Detail: "Change graceful shutdown timeout"}, "global shutdown_timeout")
	}
	d.cover("global.shutdown_timeout")
	if b.ReloadTimeout != a.ReloadTimeout {
		d.mod(DiffEntry{Kind: "global", Name: "global", Before: durStr(b.ReloadTimeout), After: durStr(a.ReloadTimeout), Detail: "Change reload timeout threshold"}, "global reload_timeout")
	}
	d.cover("global.reload_timeout")
	if b.RedactMinSecretLength != a.RedactMinSecretLength {
		d.mod(DiffEntry{Kind: "global", Name: "global", Before: fmt.Sprintf("%d", b.RedactMinSecretLength), After: fmt.Sprintf("%d", a.RedactMinSecretLength), Detail: "Change secret redaction minimum length"}, "global redact_min")
	}
	d.cover("global.redact_min_secret_length")

	bi, ai := b.Inspection, a.Inspection
	if !reflect.DeepEqual(bi, ai) {
		d.explain(candidateExplanation(
			"inspection.governed_vs_physical",
			"tradeoff",
			"global inspection",
			"Governed inspection budgets and logical guest reservations do not measure physical process memory or aggregate spool usage.",
			"Review the configured limits alongside measured memory and spool capacity; preview does not run probes or estimate runtime usage.",
			"docs/admin-runtime-hot-reload.md",
		))
	}
	if bi.Mode != ai.Mode {
		d.mod(DiffEntry{Kind: "global", Name: "global", Before: orNone(bi.Mode), After: orNone(ai.Mode), Detail: "Change process-wide inspection governor mode"}, "global inspection mode")
	}
	d.cover("global.inspection.mode")
	if inspectionSize(bi.MaxBufferedBytes) != inspectionSize(ai.MaxBufferedBytes) {
		d.mod(DiffEntry{Kind: "global", Name: "global", Before: inspectionSize(bi.MaxBufferedBytes), After: inspectionSize(ai.MaxBufferedBytes), Detail: "Change process-wide inspection byte ceiling"}, "global inspection max_buffered_bytes")
	}
	d.cover("global.inspection.max_buffered_bytes")
	if inspectionResponseHeaderSize(bi.MaxResponseHeaderBytes) != inspectionResponseHeaderSize(ai.MaxResponseHeaderBytes) {
		d.mod(DiffEntry{Kind: "global", Name: "global", Before: inspectionResponseHeaderSize(bi.MaxResponseHeaderBytes), After: inspectionResponseHeaderSize(ai.MaxResponseHeaderBytes), Detail: "Change process-wide response-header accounting ceiling"}, "global inspection max_response_header_bytes")
	}
	d.cover("global.inspection.max_response_header_bytes")
	if bi.MaxConcurrentEvaluations != ai.MaxConcurrentEvaluations {
		d.mod(DiffEntry{Kind: "global", Name: "global", Before: fmt.Sprintf("%d", bi.MaxConcurrentEvaluations), After: fmt.Sprintf("%d", ai.MaxConcurrentEvaluations), Detail: "Change process-wide inspection evaluation slots (0 means auto)"}, "global inspection max_concurrent_evaluations")
	}
	d.cover("global.inspection.max_concurrent_evaluations")
	if inspectionDuration(bi.EvaluationQueueTimeout, time.Second) != inspectionDuration(ai.EvaluationQueueTimeout, time.Second) {
		d.mod(DiffEntry{Kind: "global", Name: "global", Before: inspectionDuration(bi.EvaluationQueueTimeout, time.Second), After: inspectionDuration(ai.EvaluationQueueTimeout, time.Second), Detail: "Change process-wide inspection evaluation queue timeout"}, "global inspection evaluation_queue_timeout")
	}
	d.cover("global.inspection.evaluation_queue_timeout")
	if inspectionDuration(bi.BodyTimeout, 60*time.Second) != inspectionDuration(ai.BodyTimeout, 60*time.Second) {
		d.mod(DiffEntry{Kind: "global", Name: "global", Before: inspectionDuration(bi.BodyTimeout, 60*time.Second), After: inspectionDuration(ai.BodyTimeout, 60*time.Second), Detail: "Change process-wide inspected-body receive timeout"}, "global inspection body_timeout")
	}
	d.cover("global.inspection.body_timeout")
}

func diffGlobalCache(before, after *config.Config, d *ConfigDiff) {
	b, a := before.Cache, after.Cache
	if b.DecisionSamples != a.DecisionSamples {
		d.mod(DiffEntry{Kind: "cache", Name: "global", Detail: "Change bounded cache decision sampling"}, "cache decision_samples")
	}
	d.cover("cache.decision_samples")
	if b.Enabled != a.Enabled {
		action := "Enable"
		if !a.Enabled {
			action = "Disable"
		}
		d.mod(DiffEntry{Kind: "cache", Name: "global", Detail: action + " the response cache"}, "cache")
		d.explain(candidateExplanation(
			"cache.shared_copy",
			"tradeoff",
			"global cache",
			"Cached responses are shared copies; a configured TTL does not make every origin response cacheable or private.",
			"Check route authentication, cookie-bypass policy, and origin cache headers for each cached route.",
			"docs/cache.md",
		))
		d.cover("cache.enabled")
		d.cover("cache.memory_max_size")
		d.cover("cache.disk_path")
		d.cover("cache.disk_max_size")
		d.cover("cache.max_entry_size")
		d.cover("cache.default_ttl")
		d.cover("cache.stale_while_revalidate")
		d.cover("cache.stale_if_error")
		d.cover("cache.lock")
		d.cover("cache.lock_timeout")
		d.cover("cache.range_enabled")
		d.cover("cache.max_ranges")
		d.cover("cache.tag_headers")
		d.cover("cache.strip_tag_headers")
		d.cover("cache.reload_policy")
		return
	}
	if !a.Enabled {
		d.cover("cache.enabled")
		d.cover("cache.memory_max_size")
		d.cover("cache.disk_path")
		d.cover("cache.disk_max_size")
		d.cover("cache.max_entry_size")
		d.cover("cache.default_ttl")
		d.cover("cache.stale_while_revalidate")
		d.cover("cache.stale_if_error")
		d.cover("cache.lock")
		d.cover("cache.lock_timeout")
		d.cover("cache.range_enabled")
		d.cover("cache.max_ranges")
		d.cover("cache.tag_headers")
		d.cover("cache.strip_tag_headers")
		d.cover("cache.reload_policy")
		return
	}
	if b.MemoryMaxSize != a.MemoryMaxSize {
		d.mod(DiffEntry{Kind: "cache", Name: "global", Before: sizeStr(b.MemoryMaxSize), After: sizeStr(a.MemoryMaxSize), Detail: "Change cache memory size"}, "cache memory")
	}
	if b.DiskPath != a.DiskPath {
		d.mod(DiffEntry{Kind: "cache", Name: "global", Before: orNone(b.DiskPath), After: orNone(a.DiskPath), Detail: "Change cache disk path"}, "cache disk")
	}
	if b.DiskMaxSize != a.DiskMaxSize {
		d.mod(DiffEntry{Kind: "cache", Name: "global", Before: sizeStr(b.DiskMaxSize), After: sizeStr(a.DiskMaxSize), Detail: "Change cache disk size"}, "cache disk size")
	}
	if b.MaxEntrySize != a.MaxEntrySize {
		d.mod(DiffEntry{Kind: "cache", Name: "global", Before: sizeStr(b.MaxEntrySize), After: sizeStr(a.MaxEntrySize), Detail: "Change cache maximum entry size"}, "cache max_entry_size")
	}
	if b.DefaultTTL != a.DefaultTTL {
		d.mod(DiffEntry{Kind: "cache", Name: "global", Before: durStr(b.DefaultTTL), After: durStr(a.DefaultTTL), Detail: "Change cache default TTL"}, "cache ttl")
		d.explain(candidateExplanation(
			"cache.origin_freshness",
			"information",
			"global cache",
			"The default TTL is a fallback when the origin does not provide freshness; it does not override origin cacheability or make a private response safe to share.",
			"Review the origin Cache-Control and Expires behavior for the affected routes.",
			"docs/cache.md#freshness-and-stale-while-revalidate",
		))
	}
	if b.StaleWhileRevalidate != a.StaleWhileRevalidate {
		d.mod(DiffEntry{Kind: "cache", Name: "global", Before: durStr(b.StaleWhileRevalidate), After: durStr(a.StaleWhileRevalidate), Detail: "Change cache stale-while-revalidate window"}, "cache swr")
	}
	if b.StaleIfError != a.StaleIfError {
		d.mod(DiffEntry{Kind: "cache", Name: "global", Before: durStr(b.StaleIfError), After: durStr(a.StaleIfError), Detail: "Change cache stale-if-error window"}, "cache sif")
	}
	if b.StaleWhileRevalidate != a.StaleWhileRevalidate || b.StaleIfError != a.StaleIfError {
		d.explain(candidateExplanation(
			"cache.stale_serving",
			"tradeoff",
			"global cache",
			"Stale windows trade freshness for availability: cached content can be older while refresh runs or when the origin fails.",
			"Choose windows that match the data's acceptable staleness.",
			"docs/cache.md#freshness-and-stale-while-revalidate",
		))
	}
	if b.Lock != a.Lock {
		action := "Enable"
		if !a.Lock {
			action = "Disable"
		}
		d.mod(DiffEntry{Kind: "cache", Name: "global", Detail: action + " cache fill lock"}, "cache lock")
	}
	if b.LockTimeout != a.LockTimeout {
		d.mod(DiffEntry{Kind: "cache", Name: "global", Before: durStr(b.LockTimeout), After: durStr(a.LockTimeout), Detail: "Change cache fill-lock timeout"}, "cache lock_timeout")
	}
	if b.RangeEnabled != a.RangeEnabled {
		action := "Enable"
		if !a.RangeEnabled {
			action = "Disable"
		}
		d.mod(DiffEntry{Kind: "cache", Name: "global", Detail: action + " cache range serving"}, "cache range_enabled")
		if a.RangeEnabled {
			d.explain(candidateExplanation(
				"cache.range_full_fill",
				"tradeoff",
				"global cache",
				"A range miss can fetch and fill the full object, not just the requested byte range; this can increase origin transfer and cache-storage work.",
				"Check object sizes and origin capacity before enabling range-aware caching.",
				"docs/cache.md#range-requests",
			))
		}
	}
	if b.MaxRanges != a.MaxRanges {
		d.mod(DiffEntry{Kind: "cache", Name: "global", Before: fmt.Sprintf("%d", b.MaxRanges), After: fmt.Sprintf("%d", a.MaxRanges), Detail: "Change cache maximum ranges"}, "cache max_ranges")
	}
	if strings.Join(b.TagHeaders, ",") != strings.Join(a.TagHeaders, ",") {
		d.mod(DiffEntry{Kind: "cache", Name: "global", Before: orNone(strings.Join(b.TagHeaders, ", ")), After: orNone(strings.Join(a.TagHeaders, ", ")), Detail: "Change cache origin tag headers"}, "cache tag_headers")
	}
	if b.StripTagHeadersEnabled() != a.StripTagHeadersEnabled() {
		action := "Enable"
		if !a.StripTagHeadersEnabled() {
			action = "Disable"
		}
		d.mod(DiffEntry{Kind: "cache", Name: "global", Detail: action + " stripping of cache tag headers"}, "cache strip_tag_headers")
	}
	bReload := orDefault(strings.ToLower(strings.TrimSpace(b.ReloadPolicy)), "retain")
	aReload := orDefault(strings.ToLower(strings.TrimSpace(a.ReloadPolicy)), "retain")
	if bReload != aReload {
		d.mod(DiffEntry{Kind: "cache", Name: "global", Before: bReload, After: aReload, Detail: "Change cache reload_policy on route/backend cutover"}, "cache reload_policy")
	}
	d.cover("cache.enabled")
	d.cover("cache.memory_max_size")
	d.cover("cache.disk_path")
	d.cover("cache.disk_max_size")
	d.cover("cache.max_entry_size")
	d.cover("cache.default_ttl")
	d.cover("cache.stale_while_revalidate")
	d.cover("cache.stale_if_error")
	d.cover("cache.lock")
	d.cover("cache.lock_timeout")
	d.cover("cache.range_enabled")
	d.cover("cache.max_ranges")
	d.cover("cache.tag_headers")
	d.cover("cache.strip_tag_headers")
	d.cover("cache.reload_policy")
}

// diffGlobalCompression compares the [compression] block.
func diffGlobalCompression(before, after *config.Config, d *ConfigDiff) {
	b, a := before.Compression, after.Compression
	if b.IsEnabled() != a.IsEnabled() {
		action := "Enable"
		if !a.IsEnabled() {
			action = "Disable"
		}
		d.mod(DiffEntry{Kind: "compression", Name: "global", Detail: action + " response compression"}, "compression")
		d.cover("compression.enabled")
		d.cover("compression.encoders")
		d.cover("compression.level")
		d.cover("compression.min_size")
		d.cover("compression.precompressed")
		d.cover("compression.types")
		return
	}
	if !a.IsEnabled() {
		d.cover("compression.enabled")
		return
	}
	if strings.Join(b.Encoders, ",") != strings.Join(a.Encoders, ",") {
		d.mod(DiffEntry{Kind: "compression", Name: "global", Before: orNone(strings.Join(b.Encoders, ", ")), After: orNone(strings.Join(a.Encoders, ", ")), Detail: "Change compression encoders"}, "compression encoders")
	}
	if b.Level != a.Level {
		d.mod(DiffEntry{Kind: "compression", Name: "global", Before: fmt.Sprintf("%d", b.Level), After: fmt.Sprintf("%d", a.Level), Detail: "Change compression level"}, "compression level")
	}
	if b.MinSize != a.MinSize {
		d.mod(DiffEntry{Kind: "compression", Name: "global", Before: sizeStr(b.MinSize), After: sizeStr(a.MinSize), Detail: "Change compression minimum size"}, "compression min size")
	}
	if strings.Join(b.Types, ",") != strings.Join(a.Types, ",") {
		d.mod(DiffEntry{Kind: "compression", Name: "global", Detail: "Change compression content types"}, "compression types")
	}
	if b.Precompressed != a.Precompressed {
		action := "Enable"
		if !a.Precompressed {
			action = "Disable"
		}
		d.mod(DiffEntry{Kind: "compression", Name: "global", Detail: action + " precompressed sidecar serving"}, "compression precompressed")
	}
	d.cover("compression.enabled")
	d.cover("compression.encoders")
	d.cover("compression.level")
	d.cover("compression.min_size")
	d.cover("compression.precompressed")
	d.cover("compression.types")
}

// diffGlobalRateLimit compares the global [rate_limit] block.
func diffGlobalRateLimit(before, after *config.Config, d *ConfigDiff) {
	b, a := before.RateLimit, after.RateLimit
	if b.Enabled != a.Enabled {
		action := "Enable"
		if !a.Enabled {
			action = "Disable"
		}
		d.mod(DiffEntry{Kind: "rate_limit", Name: "global", Detail: action + " global rate limiting"}, "rate limit")
		if !a.Enabled {
			d.warn("Disabling global rate limiting removes protection against request floods.")
		}
		d.explain(candidateExplanation(
			"rate.request_not_bandwidth",
			"information",
			"global rate limit",
			"Rate and burst limit request counts, not bytes transferred; max_conns is a separate concurrent-connection cap.",
			"Use a bandwidth control separately if byte throughput is the constraint.",
			"docs/ratelimit.md",
		))
		if a.Enabled {
			addRateLimitExplanations(d, "global rate limit", a.Key)
		}
		if b.MaxConns != a.MaxConns {
			d.explain(candidateExplanation(
				"limits.connection_admission",
				"tradeoff",
				"global listener connection cap",
				"This is a concurrent-connection admission cap, not a request-rate or byte-throughput limit. Lowering it affects new admissions; already admitted connections are not terminated.",
				"Check expected concurrent connections and proxy/listener sharing before lowering the cap.",
				"docs/ratelimit.md#behaviour-matrix",
			))
		}
		d.cover("rate_limit.enabled")
		d.cover("rate_limit.key")
		d.cover("rate_limit.rate")
		d.cover("rate_limit.burst")
		d.cover("rate_limit.max_conns")
		return
	}
	if !a.Enabled {
		d.cover("rate_limit.enabled")
		return
	}
	if b.Key != a.Key || b.Rate != a.Rate || b.Burst != a.Burst {
		d.mod(DiffEntry{Kind: "rate_limit", Name: "global", Before: rlStr(&b), After: rlStr(&a), Detail: "Change global rate-limit policy"}, "rate limit policy")
		addRateLimitExplanations(d, "global rate limit", a.Key)
	}
	if b.MaxConns != a.MaxConns {
		d.mod(DiffEntry{Kind: "rate_limit", Name: "global", Before: fmt.Sprintf("%d", b.MaxConns), After: fmt.Sprintf("%d", a.MaxConns), Detail: "Change max concurrent connections"}, "rate limit max conns")
		d.explain(candidateExplanation(
			"limits.connection_admission",
			"tradeoff",
			"global listener connection cap",
			"This is a concurrent-connection admission cap, not a request-rate or byte-throughput limit. Lowering it affects new admissions; already admitted connections are not terminated.",
			"Check expected concurrent connections and proxy/listener sharing before lowering the cap.",
			"docs/ratelimit.md#behaviour-matrix",
		))
	}
	d.cover("rate_limit.enabled")
	d.cover("rate_limit.key")
	d.cover("rate_limit.rate")
	d.cover("rate_limit.burst")
	d.cover("rate_limit.max_conns")
}

const (
	pacingEnableTransitionWarning = "Enabling download pacing waits for existing unpaced requests to finish. During publication, any new serving-listener request may receive 503, including requests outside the pacing scope. Long-lived streams can cause the reload to time out."
	pacingChangeTransitionWarning = "Publishing this serving or download pacing change may temporarily return 503 to any new serving-listener request, including requests outside the pacing scope."
)

const (
	uploadPacingEnableTransitionWarning = "Enabling upload pacing returns 503 to new uploads the candidate would pace until publication. In-flight bodies it newly paces are drained, and those not yet reading are refused with 503; other requests are unaffected. If those uploads outlast reload_timeout, the reload is rolled back."
	uploadPacingChangeTransitionWarning = "Publishing this change briefly returns 503 to new uploads on routes and methods opted in before or after it. In-flight unpaced bodies it newly paces are drained, and those not yet reading are refused with 503; other requests are unaffected."
)

// warnUploadPacingTransition mirrors the reload plan: only disabled on both
// sides, rate/burst-only tuning and an unchanged serving configuration publish
// without the route-scoped upload fence.
func warnUploadPacingTransition(before, after *config.Config, d *ConfigDiff) {
	b, a := projectUploadPacing(before), projectUploadPacing(after)
	if len(b.Subpools)+len(a.Subpools) > 0 {
		warnNamedPacingTransition(before, after, d, "upload", b.Enabled, a.Enabled)
		return
	}
	switch {
	case !b.Enabled && !a.Enabled:
	case !b.Enabled:
		d.warn(uploadPacingEnableTransitionWarning)
	case server.PacingTuningOnly(before, after):
		explainNamedPacingFence(d, before, after, "upload", true, false, b.Enabled, a.Enabled, true)
	case server.SameServingConfiguration(before, after):
	case server.UploadOverrideOnlyChange(before, after):
		d.explain(candidateExplanation(
			"upload_pacing.override_change",
			"information",
			"node upload pacing",
			"When other serving configuration and externally loaded inputs are unchanged, route upload timer overrides publish without fencing or draining. Requests selected after publication use the new timers; requests already selected keep the previous timers, including those still in authentication or waiting for upload admission.",
			"Mixing this edit with another serving change, or changed external inputs, can fence new uploads on opted-in routes and return 503.",
			"docs/upload-pacing.md#lifecycle",
		))
	case server.DownloadPoolOnlyChange(before, after) && server.UploadPacingScopeEqual(before, after):
		d.explain(candidateExplanation(
			"upload_pacing.download_pool_binding_only",
			"information",
			"node upload pacing",
			"A download pool edit leaves unchanged upload routes open when externally loaded inputs are unchanged.",
			"If externally loaded inputs have changed, a reload can still fence opted-in uploads.",
			"docs/upload-pacing.md#lifecycle",
		))
	default:
		d.warn(uploadPacingChangeTransitionWarning)
	}
}

func warnDownloadPacingTransition(before, after *config.Config, d *ConfigDiff) {
	b, a := projectDownloadPacing(before), projectDownloadPacing(after)
	if len(b.Subpools)+len(a.Subpools) > 0 {
		warnNamedPacingTransition(before, after, d, "download", b.Enabled, a.Enabled)
		return
	}
	switch {
	case !b.Enabled && !a.Enabled:
	case server.PacingTuningOnly(before, after):
		d.explain(candidateExplanation(
			"download_pacing.tuning_fence_fallback", "warning", "node download pacing",
			"Flat download admission stays open for this tuning change only if Jul verifies that externally loaded serving inputs have not changed.",
			"If Jul cannot verify those inputs, publishing can briefly return 503 to any new serving-listener request, including unpaced routes.",
			"docs/download-pacing.md",
		))
	case server.SameServingConfiguration(before, after):
	case !b.Enabled:
		d.warn(pacingEnableTransitionWarning)
	case !a.Enabled:
		d.warn(pacingChangeTransitionWarning)
	case server.UploadOnlyChange(before, after) && !server.DownloadPacingScopeEqual(before, after):
		warnScopedPacingTransition(d, before, after, "Flat download pacing eligibility change", "download", false, true, b.Enabled, a.Enabled)
		d.warn("If externally loaded serving inputs changed, publication falls back to the serving-listener download fence.")
	case server.UploadOnlyChange(before, after):
		// Publication proves loaded inputs before leaving downloads open.
		d.explain(candidateExplanation(
			"download_pacing.upload_only",
			"information",
			"node download pacing",
			"An upload-only pacing edit keeps download admission open when externally loaded inputs, such as WAF rulesets, certificates and plugin modules, are unchanged.",
			"If any of those inputs changed since the live generation loaded, publication fences downloads and new serving-listener requests may receive 503.",
			"docs/upload-pacing.md#lifecycle",
		))
	default:
		if server.FlatDownloadPacingDrains(before, after) {
			d.warn(pacingChangeTransitionWarning + " Publication may wait for existing unpaced requests that become eligible; long-lived streams can cause a reload timeout.")
		} else {
			d.warn(pacingChangeTransitionWarning)
		}
	}
}

func warnNamedPacingTransition(before, after *config.Config, d *ConfigDiff, direction string, beforeEnabled, afterEnabled bool) {
	if !beforeEnabled && !afterEnabled {
		return
	}
	policy, routes := server.PacingFenceInputs(direction, before, after)
	if server.PacingTuningOnly(before, after) {
		if policy || routes {
			explainNamedPacingFence(d, before, after, direction, policy, routes, beforeEnabled, afterEnabled, true)
		}
		return
	}
	warnScopedPacingTransition(d, before, after, "Named "+direction+" pacing publication", direction, policy, routes, beforeEnabled, afterEnabled)
}

func warnScopedPacingTransition(d *ConfigDiff, before, after *config.Config, label, direction string, policy, routes, beforeEnabled, afterEnabled bool) {
	switch {
	case policy:
		d.warn("%s can temporarily return 503 for requests eligible before or after the policy change. Unrelated requests are not fenced.", label)
	case routes:
		d.warn("%s can temporarily return 503 only where the selected route, method eligibility, or pool binding changes.", label)
	default:
		return
	}
	explainNamedPacingFence(d, before, after, direction, policy, routes, beforeEnabled, afterEnabled, false)
}

func explainNamedPacingFence(d *ConfigDiff, before, after *config.Config, direction string, policy, routes, beforeEnabled, afterEnabled, conditional bool) {
	stableMatch := pacingFenceMatchStable(before, after)
	flatUploadFallback := conditional && direction == "upload" &&
		len(projectUploadPacing(before).Subpools)+len(projectUploadPacing(after).Subpools) == 0
	scope := func(c *config.Config, loc config.LocationConfig) (string, []string) {
		if flatUploadFallback {
			var methods []string
			for _, method := range loc.UploadPacingMethods {
				if len(loc.Match.Methods) == 0 || slices.Contains(loc.Match.Methods, method) {
					methods = append(methods, method)
				}
			}
			return "", methods
		}
		return pacingFenceScope(c, loc, direction)
	}
	fenceRoutes := func(c, other *config.Config, enabled bool) []string {
		var routes []string
		if !enabled {
			return routes
		}
		for si, srv := range c.Servers {
			for li := range srv.Locations {
				loc := &srv.Locations[li]
				binding, methods := scope(c, *loc)
				if !policy && stableMatch {
					alternate := &other.Servers[si].Locations[li]
					otherBinding, otherMethods := scope(other, *alternate)
					action, _ := router.ActionOf(*loc)
					otherAction, _ := router.ActionOf(*alternate)
					if action == otherAction && routeID(loc) == routeID(alternate) {
						methods = slices.DeleteFunc(methods, func(method string) bool {
							sameBinding := binding == otherBinding || (direction == "download" && method == http.MethodHead)
							return sameBinding && slices.Contains(otherMethods, method)
						})
					}
				}
				if len(methods) != 0 {
					routes = append(routes, pacingRouteLabel(srv, loc)+" ["+strings.Join(methods, ", ")+"]")
				}
			}
		}
		sort.Strings(routes)
		return routes
	}
	beforeRoutes := fenceRoutes(before, after, beforeEnabled)
	afterRoutes := fenceRoutes(after, before, afterEnabled)
	next := "Only matching requests for listed methods can receive a temporary 503. This fence is separate from the steady-state scheduling policy."
	if !policy && !stableMatch {
		next = "Route matching changed. These are conditional candidates; a request is fenced only if its selected route, eligibility or binding changes."
	}
	if conditional {
		next = "Admission stays open if Jul verifies that externally loaded serving inputs have not changed. If verification fails, see these fallback fence candidates. " + next
	}
	if afterEnabled && (!beforeEnabled || routes) {
		next += " Apply may wait for already-started requests that become paced or whose named pacing scope changes. If they do not drain within reload_timeout, Jul keeps the old configuration and lifts the fence."
	}
	explanation := candidateExplanation(direction+"_pacing.fence_scope", "warning", direction+" pacing publication fence",
		"Before: "+pacingRouteList(beforeRoutes)+". After: "+pacingRouteList(afterRoutes)+".", next, "docs/"+direction+"-pacing.md")
	for _, group := range []ConfigExplanationRouteGroup{{Label: "Before: fence candidates", Routes: beforeRoutes}, {Label: "After: fence candidates", Routes: afterRoutes}} {
		if len(group.Routes) > pacingRouteSummaryLimit {
			explanation.RouteGroups = append(explanation.RouteGroups, group)
		}
	}
	d.explain(explanation)
}

func pacingFenceMatchStable(before, after *config.Config) bool {
	if len(before.Servers) != len(after.Servers) {
		return false
	}
	for i, srv := range before.Servers {
		other := &after.Servers[i]
		if srv.Listen != other.Listen || !slices.Equal(srv.ServerNames, other.ServerNames) ||
			(srv.RedirectHTTPS != 0) != (other.RedirectHTTPS != 0) || len(srv.Locations) != len(other.Locations) {
			return false
		}
		for j := range srv.Locations {
			if !reflect.DeepEqual(srv.Locations[j].Match, other.Locations[j].Match) {
				return false
			}
		}
	}
	return true
}

func pacingFenceScope(c *config.Config, loc config.LocationConfig, direction string) (string, []string) {
	binding, methods := routePacingScope(c, loc, direction)
	if direction == "download" && binding == "" && config.NamedPacingMethods(c, loc) == nil &&
		(len(loc.Match.Methods) == 0 || slices.Contains(loc.Match.Methods, "GET")) {
		if action, err := router.ActionOf(loc); err == nil && action == router.ActionProxy && router.DownloadPacingEligible(loc, action) {
			methods = append(methods, "CONNECT (extended WebSocket only)")
		}
	}
	return binding, methods
}

func setDownloadPacingTransitionWarnings(d *ConfigDiff, before, after *config.Config) {
	warnings := d.Warnings[:0]
	for _, warning := range d.Warnings {
		if warning != pacingEnableTransitionWarning && warning != pacingChangeTransitionWarning &&
			warning != uploadPacingEnableTransitionWarning && warning != uploadPacingChangeTransitionWarning &&
			!strings.HasPrefix(warning, "Download pacing publication ") &&
			!strings.HasPrefix(warning, "Named download pacing publication ") &&
			!strings.HasPrefix(warning, "Named upload pacing publication ") {
			warnings = append(warnings, warning)
		}
	}
	d.Warnings = warnings
	explanations := d.Explanations[:0]
	for _, explanation := range d.Explanations {
		switch explanation.Code {
		case "download_pacing.live_tuning", "upload_pacing.live_tuning", "download_pacing.upload_only", "upload_pacing.override_change",
			"download_pacing.tuning_fence_fallback", "pacing.subpool_rates_oversubscribed", "pacing.subpool_bursts_oversubscribed",
			"download_pacing.scheduling_scope", "upload_pacing.scheduling_scope", "download_pacing.fence_scope", "upload_pacing.fence_scope":
		default:
			explanations = append(explanations, explanation)
		}
	}
	d.Explanations = explanations
	if after != nil {
		for _, diag := range config.PacingSubpoolDiagnostics(after) {
			d.explain(candidateExplanation(diag.Code, "warning", diag.Field, diag.Message, diag.Hint, ""))
		}
	}
	if before == nil || after == nil {
		d.warn("Download pacing serving policy is unavailable or the candidate could not be resolved; publication may wait for unpaced requests and return 503 to new serving-listener requests. Refresh this preview against the live runtime before applying.")
		return
	}
	warnDownloadPacingTransition(before, after, d)
	warnUploadPacingTransition(before, after, d)
	if b, a := projectDownloadPacing(before), projectDownloadPacing(after); pacingSchedulingChanged(b.Enabled, a.Enabled, b.LendUnusedCapacity, a.LendUnusedCapacity, b.Subpools, a.Subpools) {
		explainPacingSchedulingScope(d, before, after, "download", a.Enabled && len(a.Subpools) != 0)
	}
	if b, a := projectUploadPacing(before), projectUploadPacing(after); pacingSchedulingChanged(b.Enabled, a.Enabled, b.LendUnusedCapacity, a.LendUnusedCapacity, b.Subpools, a.Subpools) {
		explainPacingSchedulingScope(d, before, after, "upload", a.Enabled && len(a.Subpools) != 0)
	}
	explainDownloadPacingTuning(before, after, d)
	explainUploadPacingTuning(before, after, d)
	d.Explanations = finalizeExplanations(d.Explanations)
}

func pacingSchedulingChanged(beforeEnabled, afterEnabled, beforeLend, afterLend bool, beforePools, afterPools map[string]PacingSubpoolProjection) bool {
	if !beforeEnabled {
		beforePools = nil
	}
	if !afterEnabled {
		afterPools = nil
	}
	if len(beforePools) != len(afterPools) || (len(afterPools) != 0 && beforeLend != afterLend) {
		return true
	}
	for name, before := range beforePools {
		after, ok := afterPools[name]
		if !ok || (afterLend && before.ReservedRateBytesPerSecond != after.ReservedRateBytesPerSecond) {
			return true
		}
	}
	return false
}

func explainPacingSchedulingScope(d *ConfigDiff, before, after *config.Config, direction string, afterNamed bool) {
	beforeSummary, beforeRoutes := pacingSchedulingRoutes(before, direction, "Before")
	afterSummary, afterRoutes := pacingSchedulingRoutes(after, direction, "After")
	nextAction := "Only matching requests for the listed eligible methods can see different scheduling. Existing grants are not revoked. HEAD responses do not consume body credit."
	if afterNamed {
		nextAction += " Publishing named pools requires a free parent grant slot for each idle protected source in the live or proposed policy, and a scheduler lane for each protected source without a waiter. Both modes protect Global and every named pool; protected slots do not reserve byte credit. Apply leaves the active policy unchanged if there is no room; retry when the grants settle or existing waiters clear."
	}
	explanation := candidateExplanation(
		direction+"_pacing.scheduling_scope", "information", direction+" pacing scheduling scope",
		"Before: "+beforeSummary+" After: "+afterSummary,
		nextAction,
		"docs/"+direction+"-pacing.md",
	)
	explanation.RouteGroups = append(beforeRoutes, afterRoutes...)
	d.explain(explanation)
}

func pacingSchedulingRoutes(c *config.Config, direction, phase string) (string, []ConfigExplanationRouteGroup) {
	var named, direct, unpaced []string
	enabled := c.DownloadPacing != nil && c.DownloadPacing.Enabled
	if direction == "upload" {
		enabled = c.UploadPacing != nil && c.UploadPacing.Enabled
	}
	for _, srv := range c.Servers {
		for i := range srv.Locations {
			loc := &srv.Locations[i]
			label := pacingRouteLabel(srv, loc)
			if !enabled {
				unpaced = append(unpaced, label)
				continue
			}
			binding, eligible := routePacingScope(c, *loc, direction)
			if direction == "download" && slices.Contains(eligible, http.MethodHead) {
				eligible = bodyPacedMethods(direction, eligible)
				unpaced = append(unpaced, label+" [HEAD]")
				if len(eligible) == 0 {
					continue
				}
			}
			switch {
			case len(eligible) == 0:
				unpaced = append(unpaced, label)
			case binding == "":
				direct = append(direct, label+" ["+strings.Join(eligible, ", ")+"]")
			default:
				named = append(named, label+" ["+strings.Join(eligible, ", ")+"] -> "+binding)
			}
		}
	}
	var groups []ConfigExplanationRouteGroup
	var summaries []string
	for _, group := range []ConfigExplanationRouteGroup{
		{Label: "Named routes", Routes: named},
		{Label: "Eligible direct-global routes", Routes: direct},
		{Label: "Routes outside this pacing policy", Routes: unpaced},
	} {
		sort.Strings(group.Routes)
		summaries = append(summaries, group.Label+": "+pacingRouteList(group.Routes))
		if len(group.Routes) > pacingRouteSummaryLimit {
			group.Label = phase + ": " + group.Label
			groups = append(groups, group)
		}
	}
	return strings.Join(summaries, ". ") + ".", groups
}

func pacingRouteLabel(srv config.ServerConfig, loc *config.LocationConfig) string {
	label := strings.TrimSpace(srv.Listen + " " + strings.Join(srv.ServerNames, ","))
	label += " " + loc.Match.Type + " " + loc.Match.Path
	if id := routeID(loc); id != "" {
		label += " (" + id + ")"
	}
	if len(loc.Match.Headers) != 0 || len(loc.Match.Query) != 0 {
		label += " " + locationPredicateSummary(loc)
	}
	return label
}

func routePacingScope(c *config.Config, loc config.LocationConfig, direction string) (string, []string) {
	action, err := router.ActionOf(loc)
	if err != nil {
		return "", nil
	}
	binding, candidates := loc.UploadPacingSubpool, loc.UploadPacingMethods
	if direction == "download" {
		if !router.DownloadPacingEligible(loc, action) {
			return "", nil
		}
		binding, candidates = loc.DownloadPacingSubpool, []string{"GET", "HEAD"}
		if loc.DownloadPacingPost {
			candidates = append(candidates, "POST")
		}
	} else if loc.GRPC || loc.Withdrawn || action != router.ActionProxy {
		return "", nil
	}
	restricted := config.NamedPacingMethods(c, loc)
	var eligible []string
	for _, method := range candidates {
		if restricted != nil {
			if slices.Contains(restricted, method) {
				eligible = append(eligible, method)
			}
		} else if len(loc.Match.Methods) == 0 || slices.Contains(loc.Match.Methods, method) ||
			(method == "HEAD" && slices.Contains(loc.Match.Methods, "GET")) {
			eligible = append(eligible, method)
		}
	}
	return binding, eligible
}

func routePacingBindingDetail(c *config.Config, loc *config.LocationConfig, direction string) string {
	if c == nil {
		return "policy unavailable"
	}
	if direction == "download" && (c.DownloadPacing == nil || !c.DownloadPacing.Enabled) ||
		direction == "upload" && (c.UploadPacing == nil || !c.UploadPacing.Enabled) {
		return "no pacing"
	}
	binding, methods := routePacingScope(c, *loc, direction)
	methods = bodyPacedMethods(direction, methods)
	if len(methods) == 0 {
		return "no eligible methods"
	}
	if binding == "" {
		binding = "Global"
	}
	return binding + " [" + strings.Join(methods, ", ") + "]"
}

func bodyPacedMethods(direction string, methods []string) []string {
	if direction == "download" {
		return slices.DeleteFunc(methods, func(method string) bool { return method == http.MethodHead })
	}
	return methods
}

const pacingRouteSummaryLimit = 20

func pacingRouteList(routes []string) string {
	if len(routes) == 0 {
		return "none"
	}
	if len(routes) > pacingRouteSummaryLimit {
		return fmt.Sprintf("%s; %d more", strings.Join(routes[:pacingRouteSummaryLimit], "; "), len(routes)-pacingRouteSummaryLimit)
	}
	return strings.Join(routes, "; ")
}

func explainDownloadPacingTuning(before, after *config.Config, d *ConfigDiff) {
	b, a := projectDownloadPacing(before), projectDownloadPacing(after)
	if !b.Enabled || !a.Enabled || (b.RateBytesPerSecond == a.RateBytesPerSecond && b.BurstBytes == a.BurstBytes) ||
		!server.PacingTuningOnly(before, after) {
		return
	}
	d.explain(candidateExplanation(
		"download_pacing.live_tuning",
		"information",
		"node download pacing",
		"When other serving configuration and externally loaded inputs are unchanged, an enabled rate or burst-only edit keeps request admission open and updates the existing shared budget without replenishing credit.",
		"Enabling, disabling or mixing this edit with another serving change, including changed or unverified external inputs, can fence requests and temporarily return 503.",
		"docs/download-pacing.md",
	))
}

func explainUploadPacingTuning(before, after *config.Config, d *ConfigDiff) {
	b, a := projectUploadPacing(before), projectUploadPacing(after)
	if !b.Enabled || !a.Enabled || (b.RateBytesPerSecond == a.RateBytesPerSecond && b.BurstBytes == a.BurstBytes) ||
		!server.PacingTuningOnly(before, after) {
		return
	}
	d.explain(candidateExplanation(
		"upload_pacing.live_tuning",
		"information",
		"node upload pacing",
		"When other serving configuration and externally loaded inputs are unchanged, an enabled rate or burst-only edit keeps upload admission open and updates the existing upload budget without replenishing credit.",
		"Enabling, disabling, changing timeouts or route opt-ins, or mixing this edit with another serving change rebuilds handlers and may fence new uploads on opted-in routes.",
		"docs/upload-pacing.md",
	))
}

// AddDownloadPacingAdoptionWarnings uses the captured serving policy even when
// the previous managed snapshot is unavailable and no source diff can be shown.
func AddDownloadPacingAdoptionWarnings(out *AdoptPreviewResult, before, after *config.Config) {
	out.pacingCandidate = after
	if out.Diff != nil {
		setDownloadPacingTransitionWarnings(out.Diff, before, after)
		return
	}
	var d ConfigDiff
	setDownloadPacingTransitionWarnings(&d, before, after)
	for _, warning := range d.Warnings {
		out.Lint = append(out.Lint, validationError{
			Code: "download_pacing_transition", Path: "download_pacing", Summary: warning, Severity: "warning",
		})
		if warning == uploadPacingEnableTransitionWarning || warning == uploadPacingChangeTransitionWarning ||
			strings.HasPrefix(warning, "Named upload pacing publication ") {
			out.Lint[len(out.Lint)-1].Code, out.Lint[len(out.Lint)-1].Path = "upload_pacing_transition", "upload_pacing"
		}
	}
}

func diffDownloadPacing(before, after *config.Config, d *ConfigDiff) {
	b, a := projectDownloadPacing(before), projectDownloadPacing(after)
	if !reflect.DeepEqual(b, a) {
		format := func(p DownloadPacingProjection) string {
			return fmt.Sprintf("enabled=%t rate=%d bytes/s burst=%d bytes lend_unused_capacity=%t subpools=%s",
				p.Enabled, p.RateBytesPerSecond, p.BurstBytes, p.LendUnusedCapacity, formatPacingSubpools(p.Subpools))
		}
		d.mod(DiffEntry{
			Kind: "download_pacing", Name: "global",
			Before: format(b),
			After:  format(a),
			Detail: "Change shared download pacing",
		}, "download pacing")
		d.explain(candidateExplanation(
			"download_pacing.accounting",
			"tradeoff",
			"node download pacing",
			"The shared budget counts eligible content-encoded response-body bytes accepted by the response writer, not network emission. Transport queues, framing, retransmissions and unrelated traffic need uplink headroom.",
			"Size the budget below the available uplink and account for download waits and upstream admission slots.",
			"docs/traffic-protection.md",
		))
		explainDownloadPacingTuning(before, after, d)
		warnDownloadPacingTransition(before, after, d)
		explainDownloadPacingTransfer(a, d)
		explainPacingPoolPolicy(d, "download",
			pacingPoolExample(b.Enabled, b.LendUnusedCapacity, b.RateBytesPerSecond, b.Subpools),
			pacingPoolExample(a.Enabled, a.LendUnusedCapacity, a.RateBytesPerSecond, a.Subpools))
	}
	d.cover("download_pacing.enabled")
	d.cover("download_pacing.rate_bytes_per_second")
	d.cover("download_pacing.burst_bytes")
	d.cover("download_pacing.lend_unused_capacity")
	d.cover("download_pacing.subpools")
}

func formatPacingSubpools(pools map[string]PacingSubpoolProjection) string {
	names := make([]string, 0, len(pools))
	for name := range pools {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		pool := pools[name]
		parts = append(parts, fmt.Sprintf("%s:%d/%d/%d", name, pool.RateBytesPerSecond, pool.BurstBytes, pool.ReservedRateBytesPerSecond))
	}
	return strings.Join(parts, ",")
}

type pacingPolicyExample struct {
	summary    string
	named      bool
	noHeadroom bool
}

func pacingPoolExample(enabled, lending bool, rate int64, pools map[string]PacingSubpoolProjection) pacingPolicyExample {
	if !enabled {
		return pacingPolicyExample{summary: "Pacing disabled."}
	}
	if len(pools) == 0 {
		return pacingPolicyExample{summary: fmt.Sprintf("Global only: up to %d bytes/s; no named reservations.", rate)}
	}
	names := make([]string, 0, len(pools))
	var reserved int64
	for name, pool := range pools {
		names = append(names, name)
		reserved += pool.ReservedRateBytesPerSecond
	}
	sort.Strings(names)
	alone := make([]string, 0, len(names))
	competing := make([]string, 0, len(names))
	for _, name := range names {
		pool := pools[name]
		alone = append(alone, fmt.Sprintf("%s %d bytes/s", name, min(rate, pool.RateBytesPerSecond)))
		competing = append(competing, fmt.Sprintf("%s %d bytes/s reserved", name, pool.ReservedRateBytesPerSecond))
	}
	example := pacingPolicyExample{named: true, summary: "One pool active: up to " + strings.Join(alone, ", ") + ". "}
	if lending {
		headroom := max(int64(0), rate-reserved)
		example.summary += fmt.Sprintf("Pools competing: %s; %d bytes/s unreserved under full reservation demand. "+
			"Ready eligible traffic can share spare capacity up to its hard caps.", strings.Join(competing, ", "), headroom)
		example.noHeadroom = headroom == 0
	} else {
		example.summary += "Pools competing: all saved reservations are dormant. Named pools and eligible direct-global traffic share the parent without a minimum share."
	}
	return example
}

func explainPacingPoolPolicy(d *ConfigDiff, direction string, before, after pacingPolicyExample) {
	if !before.named && !after.named {
		return
	}
	if after.noHeadroom {
		d.warn("Eligible direct-global %s traffic has no unreserved capacity while all saved reservations are in demand.", direction)
	}
	d.explain(candidateExplanation(
		direction+"_pacing.pool_policy", "tradeoff", "configured "+direction+" pool policy",
		"Before: "+before.summary+" After: "+after.summary,
		"Review direct-global routes separately from unpaced routes. This is a policy example, not observed throughput or a reload-fence prediction.",
		"docs/"+direction+"-pacing.md",
	))
}

func explainDownloadPacingTransfer(policy DownloadPacingProjection, d *ConfigDiff) {
	if !policy.Enabled {
		return
	}
	const warning = "Paced downloads can retain upstream admission slots and consume configured write or send deadlines while waiting for the shared budget."
	if !slices.Contains(d.Warnings, warning) {
		d.warn("%s", warning)
	}
	if policy.RateBytesPerSecond > 0 {
		d.explain(candidateExplanation(
			"download_pacing.transfer_time",
			"tradeoff",
			"node download pacing",
			fmt.Sprintf("At the configured sustained rate, 1 GiB of eligible response body uses about %.1f seconds of shared budget time. Initial burst, concurrent downloads, network and client speeds affect actual transfer time.", float64(1<<30)/float64(policy.RateBytesPerSecond)),
			"Allow for longer transfers and shared upstream admission slots when sizing timeouts and the budget.",
			"docs/download-pacing.md",
		))
	}
}

func diffUploadPacing(before, after *config.Config, d *ConfigDiff) {
	b, a := projectUploadPacing(before), projectUploadPacing(after)
	if !reflect.DeepEqual(b, a) {
		format := func(p UploadPacingProjection) string {
			return fmt.Sprintf("enabled=%t rate=%d bytes/s burst=%d bytes lend_unused_capacity=%t subpools=%s admission=%s stall=%s max=%s",
				p.Enabled, p.RateBytesPerSecond, p.BurstBytes, p.LendUnusedCapacity, formatPacingSubpools(p.Subpools), p.AdmissionTimeout, p.ReadStallTimeout, p.MaxUploadDuration)
		}
		d.mod(DiffEntry{
			Kind: "upload_pacing", Name: "global", Before: format(b), After: format(a),
			Detail: "Change process-wide upload pacing",
		}, "upload pacing")
		d.explain(candidateExplanation(
			"upload_pacing.accounting",
			"tradeoff",
			"node upload pacing",
			"The upload budget is independent of download pacing. It charges request-body bytes read from the client once, whether WAF inspection or upstream forwarding reads them first. It does not shape the network link.",
			"Size the budget below the available downlink and allow headroom for framing, retransmissions and unpaced traffic.",
			"docs/upload-pacing.md",
		))
		explainUploadPacingTuning(before, after, d)
		warnUploadPacingTransition(before, after, d)
		explainUploadPacingSizing(a, d)
		explainPacingPoolPolicy(d, "upload",
			pacingPoolExample(b.Enabled, b.LendUnusedCapacity, b.RateBytesPerSecond, b.Subpools),
			pacingPoolExample(a.Enabled, a.LendUnusedCapacity, a.RateBytesPerSecond, a.Subpools))
	}
	d.cover("upload_pacing.enabled")
	d.cover("upload_pacing.rate_bytes_per_second")
	d.cover("upload_pacing.burst_bytes")
	d.cover("upload_pacing.lend_unused_capacity")
	d.cover("upload_pacing.subpools")
	d.cover("upload_pacing.admission_timeout")
	d.cover("upload_pacing.read_stall_timeout")
	d.cover("upload_pacing.max_upload_duration")
}

// explainUploadPacingSizing shows the largest body one upload can finish at
// the full budget rate within max_upload_duration. Concurrent uploads share it.
func explainUploadPacingSizing(policy UploadPacingProjection, d *ConfigDiff) {
	if !policy.Enabled || policy.RateBytesPerSecond <= 0 {
		return
	}
	limit, err := time.ParseDuration(policy.MaxUploadDuration)
	if err != nil {
		return
	}
	largest := float64(policy.RateBytesPerSecond) * limit.Seconds()
	d.explain(candidateExplanation(
		"upload_pacing.sizing",
		"tradeoff",
		"node upload pacing",
		fmt.Sprintf("At %d bytes/s, 1 GiB of request body uses about %.1f seconds of upload budget. Within max_upload_duration %s, a single upload with the whole budget can send at most about %.2f GiB; concurrent uploads share the rate and finish later.",
			policy.RateBytesPerSecond, float64(1<<30)/float64(policy.RateBytesPerSecond), policy.MaxUploadDuration, largest/float64(1<<30)),
		"Raise max_upload_duration for the largest expected upload at the expected concurrency, and keep read_stall_timeout and proxy read/send timeouts long enough for paced bodies.",
		"docs/upload-pacing.md#sizing",
	))
}

// diffGlobalWAF compares the global [waf] block.
func diffQuotaPolicies(before, after *config.Config, d *ConfigDiff) {
	names := make(map[string]struct{}, len(before.QuotaPolicies)+len(after.QuotaPolicies))
	for name := range before.QuotaPolicies {
		names[name] = struct{}{}
	}
	for name := range after.QuotaPolicies {
		names[name] = struct{}{}
	}
	ordered := make([]string, 0, len(names))
	for name := range names {
		ordered = append(ordered, name)
	}
	sort.Strings(ordered)
	for _, name := range ordered {
		beforePolicy, hadBefore := before.QuotaPolicies[name]
		afterPolicy, hasAfter := after.QuotaPolicies[name]
		switch {
		case !hadBefore && hasAfter:
			d.add(DiffEntry{
				Kind: "quota", Name: name, Detail: "Add application quota policy " + name,
			}, "quota policy "+name)
		case hadBefore && !hasAfter:
			d.del(DiffEntry{
				Kind: "quota", Name: name, Detail: "Remove application quota policy " + name,
			}, "quota policy "+name)
		case hadBefore && hasAfter && !reflect.DeepEqual(beforePolicy, afterPolicy):
			d.mod(DiffEntry{
				Kind: "quota", Name: name, Detail: "Change application quota policy " + name,
			}, "quota policy "+name)
		}
	}
	d.cover("quota_policies")
}

func diffAgentTraffic(before, after *config.Config, d *ConfigDiff) {
	d.cover("agent_traffic")
	if !reflect.DeepEqual(before.AgentTraffic, after.AgentTraffic) {
		d.mod(DiffEntry{Kind: "agent_traffic", Name: "global", Detail: "Change browser-agent traffic policies"}, "agent traffic policies")
		d.warn("Review browser-agent signer trust and routing actions before publishing. Rolling back local keys can restore a previously removed signer.")
	}
}

func diffGlobalWAF(before, after *config.Config, d *ConfigDiff) {
	b, a := before.WAF, after.WAF
	if b.Enabled != a.Enabled {
		action := "Enable"
		if !a.Enabled {
			action = "Disable"
		}
		d.mod(DiffEntry{Kind: "waf", Name: "global", Detail: action + " global WAF"}, "waf global")
		if a.Enabled {
			d.warn("Enabling the WAF inspects requests against the configured rules; it only enforces in binaries built with the waf tag, and the apply preflight rejects an enabled WAF otherwise.")
			d.explain(candidateExplanation(
				"waf.build_capability",
				"warning",
				"global WAF",
				"This candidate enables WAF policy. The existing validation/preflight is authoritative for build support; configuration alone does not prove that a request will be interrupted.",
				"Check the validation result and the deployed binary's capabilities before applying.",
				"docs/security-posture.md",
			))
			addWAFOutcomeLimitation(d, "global WAF")
		} else {
			d.warn("Disabling the global WAF removes rule inspection from routes that do not have a per-location override.")
			d.explain(candidateExplanation(
				"waf.effective_policy",
				"warning",
				"global WAF",
				"Disabling the global policy removes inspection only from routes that do not retain a per-location WAF override.",
				"Review the effective per-route policy in the diff.",
				"docs/configuration.md#waf",
			))
			addWAFOutcomeLimitation(d, "global WAF")
		}
		d.cover("waf.enabled")
		d.cover("waf.mode")
		d.cover("waf.crs_enabled")
		return
	}
	if !a.Enabled {
		d.cover("waf.enabled")
		return
	}
	if b.Mode != a.Mode {
		d.mod(DiffEntry{Kind: "waf", Name: "global", Before: b.Mode, After: a.Mode, Detail: "Change global WAF mode"}, "waf global mode")
		if b.Mode == "block" && a.Mode == "detect" {
			d.warn("Switching global WAF to detect mode stops blocking threats.")
		}
		switch a.Mode {
		case "detect":
			d.explain(candidateExplanation(
				"waf.detect_not_block",
				"warning",
				"global WAF",
				"Detect mode records matches but does not block them; this is a policy change, not evidence that a specific request was interrupted.",
				"Use block mode only after reviewing false-positive impact and the effective inherited policy.",
				"docs/security-posture.md",
			))
		case "block":
			d.explain(candidateExplanation(
				"waf.block_policy",
				"warning",
				"global WAF",
				"Block mode can interrupt requests that match the effective blocking policy; this candidate preview does not attribute or prove any individual request outcome.",
				"Review the effective inherited rules and false-positive impact before applying.",
				"docs/security-posture.md",
			))
		}
		addWAFOutcomeLimitation(d, "global WAF")
	}
	if b.BlockStatus != a.BlockStatus {
		d.mod(DiffEntry{Kind: "waf", Name: "global", Before: fmt.Sprintf("%d", b.BlockStatus), After: fmt.Sprintf("%d", a.BlockStatus), Detail: "Change global WAF block status"}, "waf global block_status")
		addWAFOutcomeLimitation(d, "global WAF")
	}
	if b.Paranoia != a.Paranoia {
		d.mod(DiffEntry{Kind: "waf", Name: "global", Before: fmt.Sprintf("%d", b.Paranoia), After: fmt.Sprintf("%d", a.Paranoia), Detail: "Change global WAF paranoia level"}, "waf global paranoia")
		if a.Paranoia < b.Paranoia {
			d.warn("Lowering global WAF paranoia reduces rule coverage.")
		}
	}
	if b.BlockingParanoia != a.BlockingParanoia {
		d.mod(DiffEntry{Kind: "waf", Name: "global", Before: fmt.Sprintf("%d", b.BlockingParanoia), After: fmt.Sprintf("%d", a.BlockingParanoia), Detail: "Change global WAF blocking paranoia level"}, "waf global blocking_paranoia")
		if a.BlockingParanoia < b.BlockingParanoia {
			d.warn("Lowering global WAF blocking paranoia reduces blocking rule coverage.")
		}
	}
	if b.DetectionParanoia != a.DetectionParanoia {
		d.mod(DiffEntry{Kind: "waf", Name: "global", Before: fmt.Sprintf("%d", b.DetectionParanoia), After: fmt.Sprintf("%d", a.DetectionParanoia), Detail: "Change global WAF detection paranoia level"}, "waf global detection_paranoia")
		d.explain(candidateExplanation(
			"waf.detection_vs_blocking",
			"tradeoff",
			"global WAF",
			"Detection and blocking paranoia levels are separate; raising detection does not by itself raise the blocking level.",
			"Review both levels and the configured mode when changing rule coverage.",
			"docs/security-posture.md",
		))
		addWAFOutcomeLimitation(d, "global WAF")
	}
	if b.BlockingParanoia != a.BlockingParanoia {
		d.explain(candidateExplanation(
			"waf.detection_vs_blocking",
			"tradeoff",
			"global WAF",
			"Blocking paranoia is distinct from detection paranoia; changing it affects which matches can interrupt requests under block mode.",
			"Review both levels and the effective mode when changing rule coverage.",
			"docs/security-posture.md",
		))
		addWAFOutcomeLimitation(d, "global WAF")
	}
	if formatWAFExceptionsDiff(b.Exceptions) != formatWAFExceptionsDiff(a.Exceptions) {
		d.mod(DiffEntry{
			Kind:   "waf",
			Name:   "global",
			Before: formatWAFExceptionsDiff(b.Exceptions),
			After:  formatWAFExceptionsDiff(a.Exceptions),
			Detail: fmt.Sprintf("Change global WAF exceptions (%d -> %d)", len(b.Exceptions), len(a.Exceptions)),
		}, "waf global exceptions")
		for _, exc := range a.Exceptions {
			if config.CanonicalizeWAFExceptionScope(exc) == "rule_remove" {
				d.warn("Global WAF exception removes entire rule %d (scope=rule_remove) across inheriting routes; prefer route-scoped narrow_target exceptions.", exc.RuleID)
			}
		}
		d.explain(candidateExplanation(
			"waf.exception_scope",
			"warning",
			"global WAF",
			"Global exclusions affect every route inheriting this policy; review_at is a review reminder, not an automatic enforcement expiry.",
			"Prefer a route-scoped narrow_target exclusion when only one route needs an exception.",
			"docs/security-posture.md",
		))
		addWAFOutcomeLimitation(d, "global WAF")
		d.cover("waf.exceptions")
	}
	if b.CRSEnabled != a.CRSEnabled {
		action := "Enable"
		if !a.CRSEnabled {
			action = "Disable"
		}
		d.mod(DiffEntry{Kind: "waf", Name: "global", Detail: action + " global CRS"}, "waf global crs")
		if !a.CRSEnabled {
			d.warn("Disabling the global CRS removes the core rule set.")
		}
		addWAFOutcomeLimitation(d, "global WAF")
	}
	if b.RequestBodyLimit != a.RequestBodyLimit {
		d.mod(DiffEntry{Kind: "waf", Name: "global", Before: sizeStr(b.RequestBodyLimit), After: sizeStr(a.RequestBodyLimit), Detail: "Change global WAF request body limit on global"}, "waf global body_limit")
		if a.RequestBodyLimit.Bytes() == 0 && b.RequestBodyLimit.Bytes() != 0 {
			d.warn("Removing the global WAF request body limit allows arbitrarily large uploads to be inspected.")
		}
		d.explain(candidateExplanation(
			"inspection.body_resource_cost",
			"tradeoff",
			"global WAF body inspection",
			"Body inspection can require buffering and delay streaming. Governed inspection budgets and logical guest reservations are distinct from physical memory and aggregate spool limits.",
			"Review the inspection limits and the deployment's memory/spool capacity for the routes affected.",
			"docs/admin-runtime-hot-reload.md",
		))
		addWAFOutcomeLimitation(d, "global WAF")
	}
	if b.ResponseBodyCheck != a.ResponseBodyCheck {
		action := "Enable"
		if !a.ResponseBodyCheck {
			action = "Disable"
		}
		d.mod(DiffEntry{Kind: "waf", Name: "global", Detail: action + " global WAF response body inspection"}, "waf global response_body_check")
		addBodyInspectionExplanation(d, "global WAF body inspection")
		addWAFOutcomeLimitation(d, "global WAF")
	}
	if strings.Join(b.DirectivesFiles, ",") != strings.Join(a.DirectivesFiles, ",") {
		d.mod(DiffEntry{Kind: "waf", Name: "global", Detail: "Change global WAF directives files"}, "waf global directives_files")
		addWAFOutcomeLimitation(d, "global WAF")
	}
	if b.InlineRules != a.InlineRules {
		d.mod(DiffEntry{Kind: "waf", Name: "global", Detail: "Change global WAF inline rules"}, "waf global inline_rules")
		addWAFOutcomeLimitation(d, "global WAF")
	}
	d.cover("waf.enabled")
	d.cover("waf.mode")
	d.cover("waf.crs_enabled")
	d.cover("waf.blocking_paranoia")
	d.cover("waf.detection_paranoia")
	d.cover("waf.exceptions")
}

func formatWAFExceptionsDiff(excs []config.WAFException) string {
	if len(excs) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(excs))
	for i, exc := range excs {
		scope := config.CanonicalizeWAFExceptionScope(exc)
		genID := config.WAFGeneratedExceptionIDBase + i
		entry := fmt.Sprintf("id:%d->rule:%d(%s", genID, exc.RuleID, scope)
		if exc.Target != "" {
			entry += ":" + strings.TrimSpace(exc.Target)
		}
		if len(exc.Methods) > 0 {
			entry += ",methods=" + strings.Join(exc.Methods, "|")
		}
		if exc.ReviewAt != "" {
			entry += ",review_at=" + strings.TrimSpace(exc.ReviewAt)
		}
		entry += ")"
		parts = append(parts, entry)
	}
	return strings.Join(parts, "; ")
}

func diffSecretRefs(before, after *config.Config, d *ConfigDiff) {
	bN := config.CountSecretRefs(before)
	aN := config.CountSecretRefs(after)
	if bN != aN {
		d.mod(DiffEntry{Kind: "secrets", Name: "global", Before: fmt.Sprintf("%d", bN), After: fmt.Sprintf("%d", aN), Detail: "Change secret reference count"}, "secret refs")
	}
}

// diffGlobalTracing compares the [observability.tracing] block. Tracing changes
// govern what telemetry leaves the process and where it is sent, so each is
// surfaced explicitly; enabling exports spans and is only active in binaries
// built with the otel tag.
func diffGlobalTracing(before, after *config.Config, d *ConfigDiff) {
	b, a := before.Observability.Tracing, after.Observability.Tracing
	if b.Enabled != a.Enabled {
		action := "Enable"
		if !a.Enabled {
			action = "Disable"
		}
		d.mod(DiffEntry{Kind: "tracing", Name: "global", Detail: action + " distributed tracing"}, "tracing")
		if a.Enabled {
			d.warn("Enabling tracing exports spans to the collector; it is only active in binaries built with the otel tag.")
		}
		d.cover("observability.tracing.enabled")
		d.cover("observability.tracing.endpoint")
		d.cover("observability.tracing.sample_ratio")
		return
	}
	if !a.Enabled {
		d.cover("observability.tracing.enabled")
		return
	}
	if b.Exporter != a.Exporter {
		d.mod(DiffEntry{Kind: "tracing", Name: "global", Before: orNone(b.Exporter), After: orNone(a.Exporter), Detail: "Change tracing exporter"}, "tracing exporter")
	}
	if b.Endpoint != a.Endpoint {
		d.mod(DiffEntry{Kind: "tracing", Name: "global", Before: orNone(b.Endpoint), After: orNone(a.Endpoint), Detail: "Change tracing collector endpoint"}, "tracing endpoint")
	}
	if b.SampleRatio != a.SampleRatio {
		d.mod(DiffEntry{Kind: "tracing", Name: "global", Before: fmt.Sprintf("%g", b.SampleRatio), After: fmt.Sprintf("%g", a.SampleRatio), Detail: "Change tracing sample ratio"}, "tracing sample_ratio")
	}
	if b.ServiceName != a.ServiceName {
		d.mod(DiffEntry{Kind: "tracing", Name: "global", Before: orNone(b.ServiceName), After: orNone(a.ServiceName), Detail: "Change tracing service name"}, "tracing service_name")
	}
	if b.Insecure != a.Insecure {
		d.mod(DiffEntry{Kind: "tracing", Name: "global", Detail: "Change tracing transport security"}, "tracing insecure")
		if a.Insecure {
			d.warn("Tracing now sends spans over plaintext (insecure); only use this for a local collector on a trusted network.")
		}
	}
	d.cover("observability.tracing.enabled")
	d.cover("observability.tracing.endpoint")
	d.cover("observability.tracing.sample_ratio")
}

// diffGlobalPlugins compares the declared WASM plugin set ([plugins.NAME]),
// reporting added/removed declarations and per-plugin changes to the module
// source, type, granted host capabilities, and limits. Attachment (which routes
// run a plugin) is diffed per-location in diffLocationFields.
func diffGlobalPlugins(before, after *config.Config, d *ConfigDiff) {
	for _, name := range sortedKeys(after.Plugins) {
		a := after.Plugins[name]
		b, ok := before.Plugins[name]
		if !ok {
			d.add(DiffEntry{Kind: "plugin", Name: name, After: pluginSummary(a), Detail: "Add plugin " + name}, "plugin "+name)
			d.warn("Plugin %s runs guest WASM; it only loads in binaries built with the wasmplugins tag, and the apply preflight rejects it otherwise.", name)
			continue
		}
		diffPluginFields(name, b, a, d)
	}
	for _, name := range sortedKeys(before.Plugins) {
		if _, ok := after.Plugins[name]; !ok {
			b := before.Plugins[name]
			d.del(DiffEntry{Kind: "plugin", Name: name, Before: pluginSummary(b), Detail: "Remove plugin " + name}, "plugin "+name)
		}
	}
}

// diffPluginFields reports per-plugin declaration changes between matched
// [plugins.NAME] blocks, warning when a host capability (kv/fetch) is newly
// granted.
func diffPluginFields(name string, b, a config.PluginConfig, d *ConfigDiff) {
	if pluginSource(b) != pluginSource(a) {
		d.mod(DiffEntry{Kind: "plugin", Name: name, Before: pluginSource(b), After: pluginSource(a), Detail: "Change plugin module source for " + name}, "plugin "+name+" source")
	}
	if pluginTypeOrDefault(b) != pluginTypeOrDefault(a) {
		d.mod(DiffEntry{Kind: "plugin", Name: name, Before: pluginTypeOrDefault(b), After: pluginTypeOrDefault(a), Detail: "Change plugin type for " + name}, "plugin "+name+" type")
	}
	if ba, aa := config.EffectivePluginABI(b), config.EffectivePluginABI(a); ba != aa {
		d.mod(DiffEntry{Kind: "plugin", Name: name, Before: ba, After: aa, Detail: "Change plugin ABI for " + name}, "plugin "+name+" abi")
		if aa == config.PluginABIV2 {
			d.warn("Plugin %s moves to jul-abi/v2; its module must be rebuilt against the v2 SDK, and it may subscribe to (and buffer up to max_response_body of) responses.", name)
		}
	}
	if bp, ap := pluginPin(b), pluginPin(a); bp != ap {
		d.mod(DiffEntry{Kind: "plugin", Name: name, Before: orNone(bp), After: orNone(ap), Detail: "Change plugin module sha256 pin for " + name}, "plugin "+name+" sha256")
	}
	if b.KV != a.KV {
		action := "Grant"
		if !a.KV {
			action = "Revoke"
		}
		d.mod(DiffEntry{Kind: "plugin", Name: name, Detail: fmt.Sprintf("%s KV store access for plugin %s", action, name)}, "plugin "+name+" kv")
		if a.KV {
			d.warn("Plugin %s now has KV store access; it can read and write shared key-value state.", name)
		}
	}
	if b.Fetch != a.Fetch {
		action := "Grant"
		if !a.Fetch {
			action = "Revoke"
		}
		d.mod(DiffEntry{Kind: "plugin", Name: name, Detail: fmt.Sprintf("%s outbound fetch for plugin %s", action, name)}, "plugin "+name+" fetch")
		if a.Fetch {
			d.warn("Plugin %s can now make outbound HTTP requests; it is restricted to the allowed_hosts allowlist.", name)
		}
	}
	if bf, af := strings.Join(b.AllowedHosts, ","), strings.Join(a.AllowedHosts, ","); bf != af {
		d.mod(DiffEntry{Kind: "plugin", Name: name, Before: orNone(bf), After: orNone(af), Detail: "Change plugin fetch allowlist for " + name}, "plugin "+name+" allowed_hosts")
	}
	if !stringMapEqual(b.Config, a.Config) {
		d.mod(DiffEntry{Kind: "plugin", Name: name, Detail: "Change plugin config for " + name}, "plugin "+name+" config")
	}
	if b.MemoryLimit != a.MemoryLimit {
		d.mod(DiffEntry{Kind: "plugin", Name: name, Before: sizeStr(b.MemoryLimit), After: sizeStr(a.MemoryLimit), Detail: "Change plugin memory limit for " + name}, "plugin "+name+" memory_limit")
	}
	if b.Timeout != a.Timeout {
		d.mod(DiffEntry{Kind: "plugin", Name: name, Before: durStr(b.Timeout), After: durStr(a.Timeout), Detail: "Change plugin timeout for " + name}, "plugin "+name+" timeout")
	}
	if b.MaxRequestBody != a.MaxRequestBody {
		d.mod(DiffEntry{Kind: "plugin", Name: name, Before: sizeStr(b.MaxRequestBody), After: sizeStr(a.MaxRequestBody), Detail: "Change plugin max request body for " + name}, "plugin "+name+" max_request_body")
	}
	if b.MaxResponseBody != a.MaxResponseBody {
		d.mod(DiffEntry{Kind: "plugin", Name: name, Before: sizeStr(b.MaxResponseBody), After: sizeStr(a.MaxResponseBody), Detail: "Change plugin max response body for " + name}, "plugin "+name+" max_response_body")
	}
	if b.FetchTimeout != a.FetchTimeout {
		d.mod(DiffEntry{Kind: "plugin", Name: name, Before: durStr(b.FetchTimeout), After: durStr(a.FetchTimeout), Detail: "Change plugin fetch timeout for " + name}, "plugin "+name+" fetch_timeout")
	}
	if b.MaxFetchResponse != a.MaxFetchResponse {
		d.mod(DiffEntry{Kind: "plugin", Name: name, Before: sizeStr(b.MaxFetchResponse), After: sizeStr(a.MaxFetchResponse), Detail: "Change plugin max fetch response for " + name}, "plugin "+name+" max_fetch_response")
	}
	if b.KVMaxEntries != a.KVMaxEntries {
		d.mod(DiffEntry{Kind: "plugin", Name: name, Before: fmt.Sprintf("%d", b.KVMaxEntries), After: fmt.Sprintf("%d", a.KVMaxEntries), Detail: "Change plugin KV max entries for " + name}, "plugin "+name+" kv_max_entries")
	}
	if b.KVMaxBytes != a.KVMaxBytes {
		d.mod(DiffEntry{Kind: "plugin", Name: name, Before: sizeStr(b.KVMaxBytes), After: sizeStr(a.KVMaxBytes), Detail: "Change plugin KV max bytes for " + name}, "plugin "+name+" kv_max_bytes")
	}
	if b.MaxInvocations != a.MaxInvocations {
		d.mod(DiffEntry{Kind: "plugin", Name: name, Before: fmt.Sprintf("%d", b.MaxInvocations), After: fmt.Sprintf("%d", a.MaxInvocations), Detail: "Change plugin max invocations for " + name}, "plugin "+name+" max_invocations")
	}
	if b.MaxInstances != a.MaxInstances {
		d.mod(DiffEntry{Kind: "plugin", Name: name, Before: fmt.Sprintf("%d", b.MaxInstances), After: fmt.Sprintf("%d", a.MaxInstances), Detail: "Change plugin max instances for " + name}, "plugin "+name+" max_instances")
	}
}

// pluginSource renders a plugin's module source for a diff: "inline" for an
// embedded module, or "path <file>" for a file-backed one.
func pluginSource(p config.PluginConfig) string {
	if strings.TrimSpace(p.Inline) != "" {
		return "inline"
	}
	return "path " + p.Path
}

// stringSetDiff returns the elements added to and removed from a string slice
// (set semantics, ignoring order and duplicates), used to diff a location's
// plugin middleware chain.
func stringSetDiff(before, after []string) (added, removed []string) {
	bset := make(map[string]bool, len(before))
	for _, s := range before {
		bset[s] = true
	}
	aset := make(map[string]bool, len(after))
	for _, s := range after {
		aset[s] = true
	}
	for _, s := range after {
		if !bset[s] {
			added = append(added, s)
			bset[s] = true // dedupe
		}
	}
	for _, s := range before {
		if !aset[s] {
			removed = append(removed, s)
			aset[s] = true // dedupe
		}
	}
	return added, removed
}

// stringMapEqual reports whether two string maps have identical keys and values.
func stringMapEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

// locationEffectiveWAF returns the WAF policy that applies to a location,
// taking inheritance from the global policy into account.  If the location
// does not define a WAF block at all, the global policy is returned (when
// enabled).  A nil result means no WAF protection for this location.
func locationEffectiveWAF(loc *config.LocationConfig, global config.WAFConfig) *config.WAFConfig {
	if loc.WAF != nil {
		if loc.WAF.Enabled {
			return loc.WAF
		}
		return nil
	}
	if global.Enabled {
		return &global
	}
	return nil
}

// diffStreams compares the declared [[stream]] L4 listeners, reporting added and
// removed listeners plus per-listener field changes. Streams are a slice keyed
// by their protocol + listen identity (the same key the validator dedups on), so
// a change to that identity surfaces as a remove + add rather than a modify.
func diffStreams(before, after *config.Config, d *ConfigDiff) {
	bs, as := streamIndex(before.Streams), streamIndex(after.Streams)
	for _, key := range sortedKeys(as) {
		a := as[key]
		b, ok := bs[key]
		if !ok {
			d.add(DiffEntry{Kind: "stream", Name: key, After: streamSummary(a), Detail: "Add L4 stream listener " + key}, "stream "+key)
			d.warn("Stream %s opens an L4 (TCP/UDP) listener; it only serves in binaries built with the stream tag, and a lean binary refuses to start with it.", key)
			continue
		}
		diffStreamFields(key, b, a, d)
	}
	for _, key := range sortedKeys(bs) {
		if _, ok := as[key]; !ok {
			b := bs[key]
			d.del(DiffEntry{Kind: "stream", Name: key, Before: streamSummary(b), Detail: "Remove L4 stream listener " + key}, "stream "+key)
			d.warn("Removing stream %s stops L4 proxying on that listener.", key)
		}
	}
}

// streamIndex keys a stream slice by its normalized "proto/listen" identity for
// diffing. A duplicate key (which the validated config rejects) keeps the last
// occurrence, mirroring how the runtime would treat the live set.
func streamIndex(streams []config.StreamServer) map[string]config.StreamServer {
	out := make(map[string]config.StreamServer, len(streams))
	for _, st := range streams {
		out[streamProtoOrDefault(st.Protocol)+"/"+strings.TrimSpace(st.Listen)] = st
	}
	return out
}

// diffStreamFields reports per-listener changes between two [[stream]] blocks
// with the same proto/listen identity: the default target, SNI routes, TLS
// passthrough, the PROXY protocol, and the connect/idle timeouts.
func diffStreamFields(key string, b, a config.StreamServer, d *ConfigDiff) {
	if strings.TrimSpace(b.ProxyPass) != strings.TrimSpace(a.ProxyPass) {
		d.mod(DiffEntry{Kind: "stream", Name: key, Before: orNone(b.ProxyPass), After: orNone(a.ProxyPass), Detail: "Change default backend for stream " + key}, "stream "+key+" proxy_pass")
	}
	d.cover("stream.*.proxy_pass")
	if !stringMapEqual(trimSNIRoutes(b.SNIRoutes), trimSNIRoutes(a.SNIRoutes)) {
		d.mod(DiffEntry{Kind: "stream", Name: key, Before: fmt.Sprintf("%d route%s", len(b.SNIRoutes), plural(len(b.SNIRoutes))), After: fmt.Sprintf("%d route%s", len(a.SNIRoutes), plural(len(a.SNIRoutes))), Detail: "Change SNI routes for stream " + key}, "stream "+key+" sni_routes")
	}
	d.cover("stream.*.sni_routes")
	if (len(b.ALPNRoutes) > 0 || len(a.ALPNRoutes) > 0) && !reflect.DeepEqual(b.ALPNRoutes, a.ALPNRoutes) {
		d.mod(DiffEntry{Kind: "stream", Name: key, Before: fmt.Sprintf("%d ALPN routes", len(b.ALPNRoutes)), After: fmt.Sprintf("%d ALPN routes", len(a.ALPNRoutes)), Detail: "Change offered-ALPN rules or priority for stream " + key}, "stream "+key+" alpn_routes")
	}
	d.cover("stream.*.alpn_routes")
	if b.TLSPassthrough != a.TLSPassthrough {
		d.mod(DiffEntry{Kind: "stream", Name: key, Detail: "Change TLS passthrough flag for stream " + key}, "stream "+key+" tls_passthrough")
	}
	if bp, ap := strings.ToLower(strings.TrimSpace(b.ProxyProtocol)), strings.ToLower(strings.TrimSpace(a.ProxyProtocol)); bp != ap {
		d.mod(DiffEntry{Kind: "stream", Name: key, Before: orNone(bp), After: orNone(ap), Detail: "Change PROXY protocol for stream " + key}, "stream "+key+" proxy_protocol")
	}
	if b.ConnectTimeout != a.ConnectTimeout {
		d.mod(DiffEntry{Kind: "stream", Name: key, Before: durStr(b.ConnectTimeout), After: durStr(a.ConnectTimeout), Detail: "Change connect timeout for stream " + key}, "stream "+key+" connect_timeout")
	}
	if b.IdleTimeout != a.IdleTimeout {
		d.mod(DiffEntry{Kind: "stream", Name: key, Before: durStr(b.IdleTimeout), After: durStr(a.IdleTimeout), Detail: "Change idle timeout for stream " + key}, "stream "+key+" idle_timeout")
	}
	if b.MaxUDPSessions != a.MaxUDPSessions {
		d.mod(DiffEntry{Kind: "stream", Name: key, Before: fmt.Sprintf("%d", b.MaxUDPSessions), After: fmt.Sprintf("%d", a.MaxUDPSessions), Detail: "Change max UDP sessions for stream " + key}, "stream "+key+" max_udp_sessions")
	}
}

// diffGlobalEgress compares the [egress] allow-list. Changes are restart-required
// (the dial policy is built once at startup) and are surfaced in the diff so
// the operator can review what changed before the 409 rejection.
func diffGlobalEgress(before, after *config.Config, d *ConfigDiff) {
	b, a := before.Egress, after.Egress
	if b.Enabled == a.Enabled && strings.Join(b.Allow, ",") == strings.Join(a.Allow, ",") {
		d.cover("egress.enabled")
		d.cover("egress.allow")
		return
	}
	if b.Enabled != a.Enabled {
		action := "Enable"
		if !a.Enabled {
			action = "Disable"
		}
		d.mod(DiffEntry{Kind: "egress", Name: "global", Detail: action + " egress allow-list — restart required to apply"}, "egress")
	}
	if strings.Join(b.Allow, ",") != strings.Join(a.Allow, ",") {
		d.mod(DiffEntry{Kind: "egress", Name: "global",
			Before: fmt.Sprintf("%d entries", len(b.Allow)),
			After:  fmt.Sprintf("%d entries", len(a.Allow)),
			Detail: "Change egress allow-list — restart required to apply",
		}, "egress allow")
		if len(a.Allow) < len(b.Allow) {
			d.warn("Tightening the egress allow-list restricts the server's outbound fetches (JWKS, forward-auth, discovery). The new policy takes effect on restart.")
		}
	}
	d.cover("egress.enabled")
	d.cover("egress.allow")
}

// diffGlobalAdmin compares the [admin] block. All changes are restart-required
// (the admin listener is built once at startup). The token value is never
// included in the diff output.
func diffGlobalAdmin(before, after *config.Config, d *ConfigDiff) {
	b, a := before.Admin, after.Admin
	if b.Enabled == a.Enabled && b.Listen == a.Listen && b.Token == a.Token &&
		boolPtrEqDiff(b.Console, a.Console) &&
		b.HistoryKeep == a.HistoryKeep && b.HistoryDir == a.HistoryDir &&
		b.RateLimitReadPerMin == a.RateLimitReadPerMin &&
		b.RateLimitWritePerMin == a.RateLimitWritePerMin &&
		b.RateLimitApplyPerMin == a.RateLimitApplyPerMin &&
		b.MaxEventConns == a.MaxEventConns &&
		b.AuditLogFile == a.AuditLogFile &&
		b.AuditLogRotateMaxMB == a.AuditLogRotateMaxMB &&
		b.AuditLogRotateKeep == a.AuditLogRotateKeep &&
		b.PluginUploadDir == a.PluginUploadDir &&
		b.PluginUploadMaxSize == a.PluginUploadMaxSize &&
		boolPtrEqDiff(b.PluginUploadEnabled, a.PluginUploadEnabled) {
		d.cover("admin.enabled")
		d.cover("admin.listen")
		d.cover("admin.token")
		return
	}
	if b.Token != a.Token {
		d.mod(DiffEntry{Kind: "admin", Name: "global",
			Detail: "Rotate admin bearer token — restart required to apply (the new token takes effect on restart)",
		}, "admin token")
		d.warn("The admin token change is saved but takes effect only after restart; the old token remains valid until then.")
	}
	if b.Listen != a.Listen {
		d.mod(DiffEntry{Kind: "admin", Name: "global", Before: b.Listen, After: a.Listen, Detail: "Change admin listen address — restart required"}, "admin listen")
	}
	if b.Enabled != a.Enabled {
		action := "Enable"
		if !a.Enabled {
			action = "Disable"
		}
		d.mod(DiffEntry{Kind: "admin", Name: "global", Detail: action + " admin server — restart required"}, "admin enabled")
	}
	// Summarise remaining admin-block changes without exposing values.
	if !boolPtrEqDiff(b.Console, a.Console) ||
		b.HistoryKeep != a.HistoryKeep || b.HistoryDir != a.HistoryDir ||
		b.RateLimitReadPerMin != a.RateLimitReadPerMin ||
		b.RateLimitWritePerMin != a.RateLimitWritePerMin ||
		b.RateLimitApplyPerMin != a.RateLimitApplyPerMin ||
		b.MaxEventConns != a.MaxEventConns ||
		b.AuditLogFile != a.AuditLogFile ||
		b.AuditLogRotateMaxMB != a.AuditLogRotateMaxMB ||
		b.AuditLogRotateKeep != a.AuditLogRotateKeep ||
		b.PluginUploadDir != a.PluginUploadDir ||
		b.PluginUploadMaxSize != a.PluginUploadMaxSize ||
		!boolPtrEqDiff(b.PluginUploadEnabled, a.PluginUploadEnabled) {
		d.mod(DiffEntry{Kind: "admin", Name: "global", Detail: "Change admin server settings (console, history, rate limits, audit log, plugin upload) — restart required"}, "admin settings")
	}
	d.cover("admin.enabled")
	d.cover("admin.listen")
	d.cover("admin.token")
}

// boolPtrEqDiff reports whether two *bool values are semantically equal for
// diff purposes (mirrors the restart-check helper without the server-package dep).
func boolPtrEqDiff(a, b *bool) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

// diffGlobalRBAC compares the [admin.rbac] block. It reports only role,
// principal, and token-ID-level structure: which roles/principals were added,
// removed, or changed, whether RBAC is enabled, and whether a credential was
// rotated. It NEVER emits a plaintext token, a token digest, or any other
// secret — only names, roles, permissions, disabled/expiry state, and the fact
// that a credential changed. Enabling/disabling RBAC and the policy contents
// are all hot-reloadable: the authentication mode and policy are rebuilt and
// atomically installed on a successful apply (lifecycle.HotReloadClass), so no
// restart is required to change them.
func diffGlobalRBAC(before, after *config.Config, d *ConfigDiff) {
	b, a := before.Admin.RBAC, after.Admin.RBAC

	// Every RBAC lifecycle registry path is represented here, so mark them all
	// covered up front and let the completeness pass skip them regardless of
	// which specific sub-change (or none) is emitted below.
	d.cover("admin.rbac.enabled")
	d.cover("admin.rbac.default_role")
	d.cover("admin.rbac.principals.*")
	d.cover("admin.rbac.roles.*")

	if b.Enabled != a.Enabled {
		action := "Enable"
		if !a.Enabled {
			action = "Disable"
		}
		d.mod(DiffEntry{
			Kind:           "rbac",
			Name:           "admin",
			Detail:         action + " admin RBAC — takes effect atomically on the next successful reload",
			LifecycleClass: lifecycle.HotReloadClass.String(),
		}, "rbac enabled")
		if a.Enabled {
			d.warn("Enabling RBAC replaces shared-token access with named principals; ensure at least one enabled principal holds admin:manage before applying, or you may lock yourself out of the admin API.")
		}
	}

	if b.DefaultRole != a.DefaultRole {
		d.mod(DiffEntry{Kind: "rbac", Name: "admin", Before: orNone(b.DefaultRole), After: orNone(a.DefaultRole), Detail: "Change RBAC default role for the legacy shared identity"}, "rbac default_role")
	}

	diffRBACRoles(b, a, d)
	diffRBACPrincipals(b, a, d)

	// Whole-config warnings evaluated against the candidate as a whole.
	if a.Enabled && !rbacHasAdminCapable(a, after.Admin.Token) {
		d.warn("This change would leave no enabled, admin-capable principal; applying it removes admin access. Keep at least one enabled principal (or the shared token) with admin:manage.")
	}
	if a.Enabled && strings.TrimSpace(after.Admin.Token) != "" {
		d.warn("A legacy shared admin token is still configured while RBAC is enabled; the shared credential stays valid alongside named principals. Remove admin.token to fully migrate to per-principal credentials.")
	}
}

// diffRBACRoles reports custom-role additions, removals, and permission changes
// between two RBAC configs. Permission strings are non-secret catalog values
// (also surfaced to the caller by /api/admin/me), so the diff lists the actual
// permissions and, for a change, the explicit added/removed delta — never an
// opaque count that would hide a privilege swap such as status:read → admin:manage
// (N-01). Lists are bounded so a very large role cannot flood the diff.
func diffRBACRoles(b, a config.AdminRBACConfig, d *ConfigDiff) {
	bRoles := rbacRoleMap(b.Roles)
	aRoles := rbacRoleMap(a.Roles)
	for _, name := range sortedKeys(aRoles) {
		ar := aRoles[name]
		br, ok := bRoles[name]
		if !ok {
			d.add(DiffEntry{Kind: "rbac_role", Name: name, After: rbacPermList(ar.Permissions), Detail: "Add RBAC role " + name}, "rbac role "+name)
			continue
		}
		if !rbacStringSetEqual(br.Permissions, ar.Permissions) {
			d.mod(DiffEntry{Kind: "rbac_role", Name: name, Detail: "Change permissions for RBAC role " + name + " — " + rbacPermChange(br.Permissions, ar.Permissions)}, "rbac role "+name+" permissions")
		}
	}
	for _, name := range sortedKeys(bRoles) {
		if _, ok := aRoles[name]; !ok {
			d.del(DiffEntry{Kind: "rbac_role", Name: name, Before: rbacPermList(bRoles[name].Permissions), Detail: "Remove RBAC role " + name}, "rbac role "+name)
		}
	}
}

// diffRBACPrincipals reports principal additions, removals, role changes,
// disabled/expiry transitions, and credential rotation between two RBAC configs.
// It never emits token values or hashes: a rotation is reported as a fact, not a
// value.
func diffRBACPrincipals(b, a config.AdminRBACConfig, d *ConfigDiff) {
	bP := rbacPrincipalMap(b.Principals)
	aP := rbacPrincipalMap(a.Principals)
	for _, name := range sortedKeys(aP) {
		ap := aP[name]
		bp, ok := bP[name]
		if !ok {
			d.add(DiffEntry{Kind: "rbac_principal", Name: name, After: "role " + ap.Role, Detail: "Add RBAC principal " + name}, "rbac principal "+name)
			continue
		}
		if bp.Role != ap.Role {
			d.mod(DiffEntry{Kind: "rbac_principal", Name: name, Before: "role " + bp.Role, After: "role " + ap.Role, Detail: "Change role for RBAC principal " + name}, "rbac principal "+name+" role")
		}
		if bp.Disabled != ap.Disabled {
			action := "Enable"
			if ap.Disabled {
				action = "Disable"
			}
			d.mod(DiffEntry{Kind: "rbac_principal", Name: name, Detail: action + " RBAC principal " + name}, "rbac principal "+name+" disabled")
		}
		if !bp.ExpiresAt.Equal(ap.ExpiresAt) {
			d.mod(DiffEntry{Kind: "rbac_principal", Name: name, Before: rbacExpiryLabel(bp.ExpiresAt), After: rbacExpiryLabel(ap.ExpiresAt), Detail: "Change expiry for RBAC principal " + name}, "rbac principal "+name+" expiry")
		}
		if bp.Token != ap.Token {
			d.mod(DiffEntry{Kind: "rbac_principal", Name: name, Detail: "Rotate credential for RBAC principal " + name + " (token value not shown)"}, "rbac principal "+name+" token")
		}
	}
	for _, name := range sortedKeys(bP) {
		if _, ok := aP[name]; !ok {
			d.del(DiffEntry{Kind: "rbac_principal", Name: name, Before: "role " + bP[name].Role, Detail: "Remove RBAC principal " + name}, "rbac principal "+name)
		}
	}
}

// rbacRoleMap indexes custom roles by name for diffing.
func rbacRoleMap(roles []config.AdminRole) map[string]config.AdminRole {
	out := make(map[string]config.AdminRole, len(roles))
	for _, r := range roles {
		out[r.Name] = r
	}
	return out
}

// rbacPrincipalMap indexes principals by name for diffing.
func rbacPrincipalMap(principals []config.AdminPrincipal) map[string]config.AdminPrincipal {
	out := make(map[string]config.AdminPrincipal, len(principals))
	for _, p := range principals {
		out[p.Name] = p
	}
	return out
}

// rbacPermListMax bounds how many permission names a single diff entry lists
// before summarizing the remainder, so a very large role cannot flood the diff.
const rbacPermListMax = 8

// rbacPermList renders a permission set as a sorted, de-duplicated, bounded list
// of the actual (non-secret) permission names — never an opaque count —
// summarizing any overflow beyond rbacPermListMax as "+N more".
func rbacPermList(perms []string) string {
	norm := rbacSortedUniq(perms)
	if len(norm) == 0 {
		return "none"
	}
	if len(norm) <= rbacPermListMax {
		return strings.Join(norm, ", ")
	}
	return fmt.Sprintf("%s, +%d more", strings.Join(norm[:rbacPermListMax], ", "), len(norm)-rbacPermListMax)
}

// rbacPermChange renders the explicit permission delta between two sets as
// "added …; removed …", listing the actual names so a security reviewer sees
// exactly what access a role gains or loses (N-01). rbacStringSetEqual has
// already established the sets differ, so at least one side is non-empty.
func rbacPermChange(before, after []string) string {
	added, removed := permissionSetDiff(before, after)
	var parts []string
	if len(added) > 0 {
		parts = append(parts, "added "+rbacPermList(added))
	}
	if len(removed) > 0 {
		parts = append(parts, "removed "+rbacPermList(removed))
	}
	return strings.Join(parts, "; ")
}

// permissionSetDiff returns the permissions added and removed going from before
// to after, as sorted, de-duplicated sets.
func permissionSetDiff(before, after []string) (added, removed []string) {
	bs := make(map[string]struct{}, len(before))
	for _, p := range before {
		bs[p] = struct{}{}
	}
	as := make(map[string]struct{}, len(after))
	for _, p := range after {
		as[p] = struct{}{}
	}
	for p := range as {
		if _, ok := bs[p]; !ok {
			added = append(added, p)
		}
	}
	for p := range bs {
		if _, ok := as[p]; !ok {
			removed = append(removed, p)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed
}

// rbacSortedUniq returns the permission set sorted with duplicates collapsed, so
// reordering or repeating a grant does not change how it is displayed.
func rbacSortedUniq(perms []string) []string {
	seen := make(map[string]struct{}, len(perms))
	out := make([]string, 0, len(perms))
	for _, p := range perms {
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// rbacExpiryLabel renders a principal expiry for a diff entry without leaking
// anything sensitive: "never" for the zero time, otherwise an RFC3339 UTC stamp.
func rbacExpiryLabel(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.UTC().Format(time.RFC3339)
}

// rbacStringSetEqual reports order-independent set equality of two permission
// lists (duplicates collapsed), so reordering a role's permissions is not
// flagged as a change.
func rbacStringSetEqual(x, y []string) bool {
	xs := make(map[string]struct{}, len(x))
	for _, s := range x {
		xs[s] = struct{}{}
	}
	ys := make(map[string]struct{}, len(y))
	for _, s := range y {
		ys[s] = struct{}{}
	}
	if len(xs) != len(ys) {
		return false
	}
	for s := range xs {
		if _, ok := ys[s]; !ok {
			return false
		}
	}
	return true
}

// rbacHasAdminCapable reports whether the candidate RBAC config retains at least
// one enabled, non-expired identity that grants admin:manage — either the
// synthetic legacy shared identity (when a shared token is configured) or a
// named principal. It mirrors the invariant rbac.Build enforces so the diff can
// warn before the operator applies a lockout.
func rbacHasAdminCapable(cfg config.AdminRBACConfig, legacyToken string) bool {
	if strings.TrimSpace(legacyToken) != "" {
		role := cfg.DefaultRole
		if role == "" {
			role = rbac.RoleAdmin
		}
		if roleGrantsAdminManage(cfg, role) {
			return true
		}
	}
	for _, p := range cfg.Principals {
		if p.Disabled || principalExpired(p) {
			continue
		}
		if roleGrantsAdminManage(cfg, p.Role) {
			return true
		}
	}
	return false
}

// diffGlobalMetrics compares the [observability.metrics] block. host_label is
// an atomic flag flip and hot-reloadable (#91).
func diffGlobalMetrics(before, after *config.Config, d *ConfigDiff) {
	b, a := before.Observability.Metrics, after.Observability.Metrics
	if b == a {
		d.cover("observability.metrics.host_label")
		return
	}
	if b.HostLabel != a.HostLabel {
		action := "Enable"
		if !a.HostLabel {
			action = "Disable"
		}
		d.mod(DiffEntry{Kind: "metrics", Name: "global", Detail: fmt.Sprintf("%s host_label on metrics (hot-reloadable)", action)}, "metrics host_label")
		if a.HostLabel {
			d.warn("Enabling host_label adds the request Host as a Prometheus label; unbounded host cardinality can exhaust memory — only enable when the host set is bounded.")
		}
	}
	d.cover("observability.metrics.host_label")
}

// pluginPin is a plugin's sha256 pin in canonical "sha256:<hex>" form, or ""
// when unpinned. A malformed pin is shown as written; validation rejects it.
func pluginPin(p config.PluginConfig) string {
	pin, err := config.ParseSHA256Pin(p.SHA256)
	if err != nil {
		return strings.TrimSpace(p.SHA256)
	}
	if pin == "" {
		return ""
	}
	return "sha256:" + pin
}
