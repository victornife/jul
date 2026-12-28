// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"sort"
	"strings"
	"time"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/lifecycle"
)

// LifecycleFieldProjection is a value-free field classification derived from
// the canonical lifecycle registry. It deliberately contains no configured
// before/after values.
type LifecycleFieldProjection struct {
	Class       string `json:"class"`
	Subsystem   string `json:"subsystem"`
	Reason      string `json:"reason"`
	Conditional bool   `json:"conditional,omitempty"`
}

// GlobalSettingsProjection is the complete non-secret guided-editor surface for
// [global]. Legacy global.access_log/global.error_log and all secret-bearing
// configuration are intentionally absent.
type GlobalSettingsProjection struct {
	WorkerThreads         string                              `json:"worker_threads"`
	LogLevel              string                              `json:"log_level"`
	LogFormat             string                              `json:"log_format"`
	ShutdownTimeout       string                              `json:"shutdown_timeout"`
	ReloadTimeout         string                              `json:"reload_timeout"`
	RedactMinSecretLength int                                 `json:"redact_min_secret_length"`
	Inspection            InspectionSettingsProjection        `json:"inspection"`
	Lifecycle             map[string]LifecycleFieldProjection `json:"lifecycle"`
}

// InspectionSettingsProjection retains the editable baseline's resolved
// values. Nil pointers remain distinguishable from explicit zero durations.
type InspectionSettingsProjection struct {
	Mode                     string           `json:"mode"`
	MaxBufferedBytes         *config.Size     `json:"max_buffered_bytes"`
	MaxGuestCapacityBytes    *config.Size     `json:"max_guest_capacity_bytes"`
	MaxResponseHeaderBytes   *config.Size     `json:"max_response_header_bytes"`
	MaxConcurrentEvaluations int              `json:"max_concurrent_evaluations"`
	EvaluationQueueTimeout   *config.Duration `json:"evaluation_queue_timeout"`
	BodyTimeout              *config.Duration `json:"body_timeout"`
}

// CompleteCompressionProjection retains every editable compression value even
// while compression is disabled, so dormant values round-trip unchanged.
type CompleteCompressionProjection struct {
	Enabled       bool     `json:"enabled"`
	Encoders      []string `json:"encoders"`
	Level         int      `json:"level"`
	MinSize       string   `json:"min_size"`
	Types         []string `json:"types"`
	Precompressed bool     `json:"precompressed"`
}

// GlobalRateLimitProjection is intentionally distinct from the per-location
// RateLimitProjection. max_conns is listener-global and never gains route-level
// semantics through this contract.
type GlobalRateLimitProjection struct {
	Enabled  bool   `json:"enabled"`
	Rate     int    `json:"rate"`
	Burst    int    `json:"burst"`
	Key      string `json:"key"`
	MaxConns int    `json:"max_conns"`
}

// DownloadPacingProjection reports persisted settings, not measured throughput.
type DownloadPacingProjection struct {
	Enabled            bool                               `json:"enabled"`
	Available          bool                               `json:"available"`
	RateBytesPerSecond int64                              `json:"rate_bytes_per_second"`
	BurstBytes         int64                              `json:"burst_bytes"`
	LendUnusedCapacity bool                               `json:"lend_unused_capacity"`
	Subpools           map[string]PacingSubpoolProjection `json:"subpools"`
}

type PacingSubpoolProjection struct {
	RateBytesPerSecond         int64 `json:"rate_bytes_per_second"`
	BurstBytes                 int64 `json:"burst_bytes"`
	ReservedRateBytesPerSecond int64 `json:"reserved_rate_bytes_per_second"`
}

// DownloadPacingRuntimeProjection is a sampled process-wide budget, separate
// from the editable configuration, which may be staged for restart.
type DownloadPacingRuntimeProjection struct {
	Enabled               bool                             `json:"enabled"`
	LendUnusedCapacity    bool                             `json:"lend_unused_capacity"`
	PostRoutes            int                              `json:"post_routes"`
	RateBytesPerSecond    int64                            `json:"rate_bytes_per_second"`
	BurstBytes            int64                            `json:"burst_bytes"`
	AvailableBytes        int64                            `json:"available_bytes"`
	Waiters               int                              `json:"waiters"`
	Outstanding           int                              `json:"outstanding"`
	ReservedBytes         int64                            `json:"reserved_bytes"`
	ChargedBytes          uint64                           `json:"charged_bytes"`
	Waits                 uint64                           `json:"waits"`
	QueueRejected         uint64                           `json:"queue_rejected"`
	PostAdmissionRefusals uint64                           `json:"post_admission_refusals"`
	Subpools              []PacingSubpoolRuntimeProjection `json:"subpools,omitempty"`
}

type PacingSubpoolRuntimeProjection struct {
	Name string `json:"name"`
	PacingSubpoolProjection
	Waiters                   int     `json:"waiters"`
	Outstanding               int     `json:"outstanding"`
	ChargedBytes              uint64  `json:"charged_bytes"`
	Waits                     uint64  `json:"waits"`
	QueueRejected             uint64  `json:"queue_rejected"`
	ReservedDemandReadyEvents uint64  `json:"reserved_demand_ready_events"`
	LastReservedDemandReadyAt string  `json:"last_reserved_demand_ready_at,omitempty"`
	SettledBytesPerSecond     *uint64 `json:"settled_bytes_per_second,omitempty"`
	ThroughputWindowSeconds   int     `json:"throughput_window_seconds,omitempty"`
}

func projectPacingSubpoolRuntime(pools []downloadbudget.SubpoolSnapshot) []PacingSubpoolRuntimeProjection {
	if len(pools) == 0 {
		return nil
	}
	out := make([]PacingSubpoolRuntimeProjection, 0, len(pools))
	for _, p := range pools {
		entry := PacingSubpoolRuntimeProjection{
			Name: p.Name, PacingSubpoolProjection: PacingSubpoolProjection{
				RateBytesPerSecond: p.Policy.Rate, BurstBytes: p.Policy.Burst,
				ReservedRateBytesPerSecond: p.ReservedRateBytesPerSecond,
			},
			Waiters: p.Waiters, Outstanding: p.Outstanding, ChargedBytes: p.ChargedBytes,
			Waits: p.Waits, QueueRejected: p.QueueRejected, ReservedDemandReadyEvents: p.ReservedDemandReadyEvents,
		}
		if !p.LastReservedDemandReady.IsZero() {
			entry.LastReservedDemandReadyAt = p.LastReservedDemandReady.UTC().Format(time.RFC3339Nano)
		}
		if p.SettledBytesPerSecond != nil {
			entry.SettledBytesPerSecond = p.SettledBytesPerSecond
			entry.ThroughputWindowSeconds = downloadbudget.ThroughputWindowSeconds
		}
		out = append(out, entry)
	}
	return out
}

// CompleteCacheProjection preserves every current [cache] schema field. The
// memory_max compatibility alias remains for one release while the canonical
// memory_max_size name is adopted by the guided editor.
type CompleteCacheProjection struct {
	DecisionSamples      bool     `json:"decision_samples"`
	Enabled              bool     `json:"enabled"`
	MemoryMaxSize        string   `json:"memory_max_size"`
	MemoryMax            string   `json:"memory_max,omitempty"`
	DiskPath             string   `json:"disk_path"`
	DiskMaxSize          string   `json:"disk_max_size"`
	MaxEntrySize         string   `json:"max_entry_size"`
	DefaultTTL           string   `json:"default_ttl"`
	StaleWhileRevalidate string   `json:"stale_while_revalidate"`
	StaleIfError         string   `json:"stale_if_error"`
	Lock                 bool     `json:"lock"`
	LockTimeout          string   `json:"lock_timeout"`
	RangeEnabled         bool     `json:"range_enabled"`
	MaxRanges            int      `json:"max_ranges"`
	TagHeaders           []string `json:"tag_headers,omitempty"`
	StripTagHeaders      bool     `json:"strip_tag_headers"`
}

// ServerLimitsProjection is the smallest adjacent safe projection needed to
// seed server_set_limits without hard-coded defaults. It contains no route
// action/upstream detail and no secret-bearing fields.
type ServerLimitsProjection struct {
	Listen            string   `json:"listen"`
	ServerNames       []string `json:"server_names,omitempty"`
	ClientMaxBodySize string   `json:"client_max_body_size"`
	ReadTimeout       string   `json:"read_timeout"`
	WriteTimeout      string   `json:"write_timeout"`
	IdleTimeout       string   `json:"idle_timeout"`
}

// UploadPacingProjection reports persisted [upload_pacing] settings. Duration
// fields are effective values, so omitted settings show their defaults.
type UploadPacingProjection struct {
	Enabled            bool                               `json:"enabled"`
	RateBytesPerSecond int64                              `json:"rate_bytes_per_second"`
	BurstBytes         int64                              `json:"burst_bytes"`
	LendUnusedCapacity bool                               `json:"lend_unused_capacity"`
	Subpools           map[string]PacingSubpoolProjection `json:"subpools"`
	AdmissionTimeout   string                             `json:"admission_timeout"`
	ReadStallTimeout   string                             `json:"read_stall_timeout"`
	MaxUploadDuration  string                             `json:"max_upload_duration"`
}

// UploadPacingRuntimeProjection is the sampled process-wide upload budget.
type UploadPacingRuntimeProjection struct {
	Enabled            bool                             `json:"enabled"`
	LendUnusedCapacity bool                             `json:"lend_unused_capacity"`
	Routes             int                              `json:"routes"`
	RateBytesPerSecond int64                            `json:"rate_bytes_per_second"`
	BurstBytes         int64                            `json:"burst_bytes"`
	AvailableBytes     int64                            `json:"available_bytes"`
	Waiters            int                              `json:"waiters"`
	Outstanding        int                              `json:"outstanding"`
	ReservedBytes      int64                            `json:"reserved_bytes"`
	ChargedBytes       uint64                           `json:"charged_bytes"`
	Waits              uint64                           `json:"waits"`
	QueueRejected      uint64                           `json:"queue_rejected"`
	Refusals           uint64                           `json:"refusals"`
	Failures           uint64                           `json:"failures"`
	Subpools           []PacingSubpoolRuntimeProjection `json:"subpools,omitempty"`
}

// issue81TrafficControlsProjection is the v2 wire response for the existing
// Global & Traffic Controls area. Keeping it separate from the legacy internal
// projection avoids widening the per-location rate-limit contract.
type issue81TrafficControlsProjection struct {
	ConfigAuthority       string                           `json:"config_authority,omitempty"`
	BaseVersion           string                           `json:"base_version,omitempty"`
	Global                *GlobalSettingsProjection        `json:"global"`
	Compression           *CompleteCompressionProjection   `json:"compression"`
	RateLimit             *GlobalRateLimitProjection       `json:"rate_limit"`
	DownloadPacing        DownloadPacingProjection         `json:"download_pacing"`
	DownloadPacingRuntime *DownloadPacingRuntimeProjection `json:"download_pacing_runtime,omitempty"`
	UploadPacing          UploadPacingProjection           `json:"upload_pacing"`
	UploadPacingRuntime   *UploadPacingRuntimeProjection   `json:"upload_pacing_runtime,omitempty"`
	QuotaPolicies         []QuotaPolicyProjection          `json:"quota_policies"`
	AgentTraffic          []agentTrafficPolicyProjection   `json:"agent_traffic,omitempty"`
	AdmissionPolicies     []AdmissionPolicyProjection      `json:"admission_policies"`
	Cache                 *CompleteCacheProjection         `json:"cache"`
	Servers               []ServerLimitsProjection         `json:"servers"`
	Tracing               *TracingProjection               `json:"tracing,omitempty"`
	AccessLog             *AccessLogProjection             `json:"access_log,omitempty"`
}

func lifecycleFieldProjection(path string) LifecycleFieldProjection {
	entry, ok := lifecycle.Lookup(path)
	if !ok {
		return LifecycleFieldProjection{
			Class:     "unclassified",
			Subsystem: "unknown",
			Reason:    "No lifecycle disposition is registered; apply must fail closed.",
		}
	}
	return LifecycleFieldProjection{
		Class:       entry.Class.String(),
		Subsystem:   string(entry.Subsystem),
		Reason:      entry.Reason,
		Conditional: entry.Conditional,
	}
}

func projectGlobalSettings(c *config.Config) *GlobalSettingsProjection {
	workerThreads := strings.TrimSpace(c.Global.WorkerThreads)
	if workerThreads == "" {
		workerThreads = "auto"
	}
	return &GlobalSettingsProjection{
		WorkerThreads:         workerThreads,
		LogLevel:              c.Global.LogLevel,
		LogFormat:             c.Global.LogFormat,
		ShutdownTimeout:       string(mustMarshal(c.Global.ShutdownTimeout.MarshalText())),
		ReloadTimeout:         string(mustMarshal(c.Global.ReloadTimeout.MarshalText())),
		RedactMinSecretLength: c.Global.RedactMinSecretLength,
		Inspection: InspectionSettingsProjection{
			Mode:                     c.Global.Inspection.Mode,
			MaxBufferedBytes:         c.Global.Inspection.MaxBufferedBytes,
			MaxGuestCapacityBytes:    c.Global.Inspection.MaxGuestCapacityBytes,
			MaxResponseHeaderBytes:   c.Global.Inspection.MaxResponseHeaderBytes,
			MaxConcurrentEvaluations: c.Global.Inspection.MaxConcurrentEvaluations,
			EvaluationQueueTimeout:   c.Global.Inspection.EvaluationQueueTimeout,
			BodyTimeout:              c.Global.Inspection.BodyTimeout,
		},
		Lifecycle: map[string]LifecycleFieldProjection{
			"worker_threads":                        lifecycleFieldProjection("global.worker_threads"),
			"log_level":                             lifecycleFieldProjection("global.log_level"),
			"log_format":                            lifecycleFieldProjection("global.log_format"),
			"shutdown_timeout":                      lifecycleFieldProjection("global.shutdown_timeout"),
			"reload_timeout":                        lifecycleFieldProjection("global.reload_timeout"),
			"redact_min_secret_length":              lifecycleFieldProjection("global.redact_min_secret_length"),
			"inspection.mode":                       lifecycleFieldProjection("global.inspection.mode"),
			"inspection.max_buffered_bytes":         lifecycleFieldProjection("global.inspection.max_buffered_bytes"),
			"inspection.max_guest_capacity_bytes":   lifecycleFieldProjection("global.inspection.max_guest_capacity_bytes"),
			"inspection.max_response_header_bytes":  lifecycleFieldProjection("global.inspection.max_response_header_bytes"),
			"inspection.max_concurrent_evaluations": lifecycleFieldProjection("global.inspection.max_concurrent_evaluations"),
			"inspection.evaluation_queue_timeout":   lifecycleFieldProjection("global.inspection.evaluation_queue_timeout"),
			"inspection.body_timeout":               lifecycleFieldProjection("global.inspection.body_timeout"),
		},
	}
}

func projectCompressionSettings(c *config.Config) *CompleteCompressionProjection {
	return &CompleteCompressionProjection{
		Enabled:       c.Compression.IsEnabled(),
		Encoders:      append([]string{}, c.Compression.Encoders...),
		Level:         c.Compression.Level,
		MinSize:       string(mustMarshal(c.Compression.MinSize.MarshalText())),
		Types:         append([]string{}, c.Compression.Types...),
		Precompressed: c.Compression.Precompressed,
	}
}

func projectGlobalRateLimit(c *config.Config) *GlobalRateLimitProjection {
	return &GlobalRateLimitProjection{
		Enabled:  c.RateLimit.Enabled,
		Rate:     c.RateLimit.Rate,
		Burst:    c.RateLimit.Burst,
		Key:      c.RateLimit.Key,
		MaxConns: c.RateLimit.MaxConns,
	}
}

func projectDownloadPacing(c *config.Config) DownloadPacingProjection {
	if c.DownloadPacing == nil {
		return DownloadPacingProjection{
			Available: config.DownloadPacingAvailable,
			Subpools:  map[string]PacingSubpoolProjection{},
		}
	}
	return DownloadPacingProjection{
		Enabled:            c.DownloadPacing.Enabled,
		Available:          config.DownloadPacingAvailable,
		RateBytesPerSecond: c.DownloadPacing.RateBytesPerSecond,
		BurstBytes:         c.DownloadPacing.BurstBytes,
		LendUnusedCapacity: c.DownloadPacing.LendUnusedCapacity,
		Subpools:           projectPacingSubpools(c.DownloadPacing.Subpools),
	}
}

func projectUploadPacing(c *config.Config) UploadPacingProjection {
	p := c.UploadPacing
	out := UploadPacingProjection{
		AdmissionTimeout:  p.EffectiveAdmissionTimeout().String(),
		ReadStallTimeout:  p.EffectiveReadStallTimeout().String(),
		MaxUploadDuration: p.EffectiveMaxUploadDuration().String(),
		Subpools:          map[string]PacingSubpoolProjection{},
	}
	if p != nil {
		out.Enabled = p.Enabled
		out.RateBytesPerSecond = p.RateBytesPerSecond
		out.BurstBytes = p.BurstBytes
		out.LendUnusedCapacity = p.LendUnusedCapacity
		out.Subpools = projectPacingSubpools(p.Subpools)
	}
	return out
}

func projectPacingSubpools(pools map[string]config.PacingSubpoolConfig) map[string]PacingSubpoolProjection {
	out := make(map[string]PacingSubpoolProjection, len(pools))
	for name, pool := range pools {
		out[name] = PacingSubpoolProjection{
			RateBytesPerSecond:         pool.RateBytesPerSecond,
			BurstBytes:                 pool.BurstBytes,
			ReservedRateBytesPerSecond: pool.ReservedRateBytesPerSecond,
		}
	}
	return out
}

func projectCacheSettings(c *config.Config) *CompleteCacheProjection {
	memory := string(mustMarshal(c.Cache.MemoryMaxSize.MarshalText()))
	return &CompleteCacheProjection{
		Enabled:              c.Cache.Enabled,
		DecisionSamples:      c.Cache.DecisionSamples,
		MemoryMaxSize:        memory,
		MemoryMax:            memory,
		DiskPath:             c.Cache.DiskPath,
		DiskMaxSize:          string(mustMarshal(c.Cache.DiskMaxSize.MarshalText())),
		MaxEntrySize:         string(mustMarshal(c.Cache.MaxEntrySize.MarshalText())),
		DefaultTTL:           string(mustMarshal(c.Cache.DefaultTTL.MarshalText())),
		StaleWhileRevalidate: string(mustMarshal(c.Cache.StaleWhileRevalidate.MarshalText())),
		StaleIfError:         string(mustMarshal(c.Cache.StaleIfError.MarshalText())),
		Lock:                 c.Cache.Lock,
		LockTimeout:          string(mustMarshal(c.Cache.LockTimeout.MarshalText())),
		RangeEnabled:         c.Cache.RangeEnabled,
		MaxRanges:            c.Cache.MaxRanges,
		TagHeaders:           append([]string(nil), c.Cache.TagHeaders...),
		StripTagHeaders:      c.Cache.StripTagHeadersEnabled(),
	}
}

func projectServerLimits(c *config.Config) []ServerLimitsProjection {
	out := make([]ServerLimitsProjection, 0, len(c.Servers))
	for i := range c.Servers {
		srv := &c.Servers[i]
		out = append(out, ServerLimitsProjection{
			Listen:            srv.Listen,
			ServerNames:       append([]string(nil), srv.ServerNames...),
			ClientMaxBodySize: string(mustMarshal(srv.ClientMaxBodySize.MarshalText())),
			ReadTimeout:       string(mustMarshal(srv.ReadTimeout.MarshalText())),
			WriteTimeout:      string(mustMarshal(srv.WriteTimeout.MarshalText())),
			IdleTimeout:       string(mustMarshal(srv.IdleTimeout.MarshalText())),
		})
	}
	return out
}

func projectIssue81TrafficControls(c *config.Config) issue81TrafficControlsProjection {
	legacy := projectTrafficControls(c)
	return issue81TrafficControlsProjection{
		Global:            projectGlobalSettings(c),
		Compression:       projectCompressionSettings(c),
		RateLimit:         projectGlobalRateLimit(c),
		DownloadPacing:    projectDownloadPacing(c),
		UploadPacing:      projectUploadPacing(c),
		QuotaPolicies:     projectQuotaPolicies(c),
		AdmissionPolicies: projectAdmissionPolicies(c),
		AgentTraffic:      projectAgentTraffic(c),
		Cache:             projectCacheSettings(c),
		Servers:           projectServerLimits(c),
		Tracing:           legacy.Tracing,
		AccessLog:         legacy.AccessLog,
	}
}

type agentTrafficAttachment struct {
	Listen    string `json:"listen"`
	RouteID   string `json:"route_id,omitempty"`
	MatchType string `json:"match_type"`
	Path      string `json:"path"`
}

type agentTrafficPolicyProjection struct {
	Attachments []agentTrafficAttachment `json:"attachments,omitempty"`
	Name        string                   `json:"name"`
	Mode        string                   `json:"mode"`
	Routes      int                      `json:"routes"`
	Signers     int                      `json:"signers"`
	Feeds       int                      `json:"feeds"`
}

func projectAgentTraffic(c *config.Config) []agentTrafficPolicyProjection {
	routes := make(map[string][]agentTrafficAttachment, len(c.AgentTraffic))
	for _, server := range c.Servers {
		for _, route := range server.Locations {
			if route.AgentTraffic != "" {
				entry := agentTrafficAttachment{Listen: server.Listen, MatchType: route.Match.Type, Path: route.Match.Path}
				if route.RouteID != nil {
					entry.RouteID = *route.RouteID
				}
				routes[route.AgentTraffic] = append(routes[route.AgentTraffic], entry)
			}
		}
	}
	var out []agentTrafficPolicyProjection
	for name, policy := range c.AgentTraffic {
		if config.ContainsSecretRef(name) {
			continue
		}
		mode := policy.Mode
		if mode == "" {
			mode = "observe"
		}
		out = append(out, agentTrafficPolicyProjection{
			Name: name, Mode: mode, Routes: len(routes[name]), Attachments: routes[name], Signers: len(policy.Signers), Feeds: len(policy.Feeds),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
