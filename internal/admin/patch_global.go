// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"jul/internal/config"
	"jul/internal/downloadbudget"
)

func applyRouteRateLimit(c *config.Config, req patchRequest) (string, error) {
	loc, err := findLocation(c, req.locationTarget())
	if err != nil {
		return "", err
	}
	p := req.RateLimit
	if p == nil {
		return "", fmt.Errorf("route_set_rate_limit: rate_limit payload is required")
	}
	if p.MaxConns != nil {
		return "", fmt.Errorf("route_set_rate_limit: max_conns is valid only for rate_limit_global_set")
	}

	// route_set_rate_limit predates sparse global patches and remains a complete
	// route-policy replacement. Missing enabled therefore retains its legacy
	// zero-value meaning (disabled), while missing burst/key retain the existing
	// defaulting behavior for an enabled policy.
	enabled := p.Enabled != nil && *p.Enabled
	if enabled {
		rate := 0
		if p.Rate != nil {
			rate = *p.Rate
		}
		if rate <= 0 {
			return "", fmt.Errorf("route_set_rate_limit: rate must be > 0")
		}
		burst := 0
		if p.Burst != nil {
			burst = *p.Burst
		}
		if burst <= 0 {
			burst = rate
		}
		key := ""
		if p.Key != nil {
			key = strings.TrimSpace(*p.Key)
		}
		if key == "" {
			key = "ip"
		}
		if !config.ValidRateKey(key) {
			return "", fmt.Errorf("route_set_rate_limit: invalid key %q", key)
		}

		if loc.RateLimit == nil {
			loc.RateLimit = &config.RateLimitConfig{}
		}
		loc.RateLimit.Enabled = true
		loc.RateLimit.Rate = rate
		loc.RateLimit.Burst = burst
		loc.RateLimit.Key = key
	} else if loc.RateLimit != nil {
		loc.RateLimit.Enabled = false
	}

	if loc.RateLimit != nil && loc.RateLimit.Enabled {
		return fmt.Sprintf("route %s%s rate limit set (%d req/s, burst %d, key %s)",
			req.Listen, req.Path, loc.RateLimit.Rate, loc.RateLimit.Burst, loc.RateLimit.Key), nil
	}
	return fmt.Sprintf("route %s%s rate limit disabled", req.Listen, req.Path), nil
}

func applyGlobalSet(c *config.Config, p *globalPatch) (string, error) {
	if p == nil {
		return "", fmt.Errorf("global_set: global payload is required")
	}
	if !hasGlobalFields(p) {
		return "", fmt.Errorf("global_set: at least one field is required")
	}

	next := c.Global
	changed := make([]string, 0, 6)

	if p.WorkerThreads != nil {
		value, err := canonicalWorkerThreads(*p.WorkerThreads)
		if err != nil {
			return "", fmt.Errorf("global_set: worker_threads: %w", err)
		}
		if next.WorkerThreads != value {
			changed = append(changed, "worker_threads")
		}
		next.WorkerThreads = value
	}
	if p.LogLevel != nil {
		value := strings.TrimSpace(*p.LogLevel)
		switch value {
		case "debug", "info", "warn", "error":
		default:
			return "", fmt.Errorf("global_set: log_level must be debug, info, warn, or error")
		}
		if next.LogLevel != value {
			changed = append(changed, "log_level")
		}
		next.LogLevel = value
	}
	if p.LogFormat != nil {
		value := strings.TrimSpace(*p.LogFormat)
		switch value {
		case "text", "json":
		default:
			return "", fmt.Errorf("global_set: log_format must be text or json")
		}
		if next.LogFormat != value {
			changed = append(changed, "log_format")
		}
		next.LogFormat = value
	}
	if p.ShutdownTimeout != nil {
		value, err := positiveDuration("shutdown_timeout", *p.ShutdownTimeout)
		if err != nil {
			return "", fmt.Errorf("global_set: %w", err)
		}
		if next.ShutdownTimeout != value {
			changed = append(changed, "shutdown_timeout")
		}
		next.ShutdownTimeout = value
	}
	if p.ReloadTimeout != nil {
		value, err := positiveDuration("reload_timeout", *p.ReloadTimeout)
		if err != nil {
			return "", fmt.Errorf("global_set: %w", err)
		}
		if next.ReloadTimeout != value {
			changed = append(changed, "reload_timeout")
		}
		next.ReloadTimeout = value
	}
	if p.RedactMinSecretLength != nil {
		if *p.RedactMinSecretLength < 0 {
			return "", fmt.Errorf("global_set: redact_min_secret_length must be >= 0")
		}
		if next.RedactMinSecretLength != *p.RedactMinSecretLength {
			changed = append(changed, "redact_min_secret_length")
		}
		next.RedactMinSecretLength = *p.RedactMinSecretLength
	}
	if p.Inspection != nil {
		ip := p.Inspection
		if !hasInspectionFields(ip) {
			return "", fmt.Errorf("global_set: inspection payload must contain at least one field")
		}
		inspection := next.Inspection
		if ip.Mode != nil {
			value := strings.TrimSpace(*ip.Mode)
			if value != "enforce" && value != "observe" {
				return "", fmt.Errorf("global_set: inspection.mode must be enforce or observe")
			}
			if inspection.Mode != value {
				changed = append(changed, "inspection.mode")
			}
			inspection.Mode = value
		}
		if ip.MaxBufferedBytes != nil {
			var value config.Size
			if err := value.UnmarshalText([]byte(strings.TrimSpace(*ip.MaxBufferedBytes))); err != nil {
				return "", fmt.Errorf("global_set: inspection.max_buffered_bytes: %w", err)
			}
			if value <= 0 {
				return "", fmt.Errorf("global_set: inspection.max_buffered_bytes must be positive")
			}
			if inspection.MaxBufferedBytes == nil || *inspection.MaxBufferedBytes != value {
				changed = append(changed, "inspection.max_buffered_bytes")
			}
			inspection.MaxBufferedBytes = &value
		}
		if ip.MaxGuestCapacityBytes != nil {
			var value config.Size
			if err := value.UnmarshalText([]byte(strings.TrimSpace(*ip.MaxGuestCapacityBytes))); err != nil {
				return "", fmt.Errorf("global_set: inspection.max_guest_capacity_bytes: %w", err)
			}
			if value <= 0 {
				return "", fmt.Errorf("global_set: inspection.max_guest_capacity_bytes must be positive")
			}
			if inspection.MaxGuestCapacityBytes == nil || *inspection.MaxGuestCapacityBytes != value {
				changed = append(changed, "inspection.max_guest_capacity_bytes")
			}
			inspection.MaxGuestCapacityBytes = &value
		}
		if ip.MaxResponseHeaderBytes != nil {
			var value config.Size
			if err := value.UnmarshalText([]byte(strings.TrimSpace(*ip.MaxResponseHeaderBytes))); err != nil {
				return "", fmt.Errorf("global_set: inspection.max_response_header_bytes: %w", err)
			}
			if value <= 0 {
				return "", fmt.Errorf("global_set: inspection.max_response_header_bytes must be positive")
			}
			if inspection.MaxResponseHeaderBytes == nil || *inspection.MaxResponseHeaderBytes != value {
				changed = append(changed, "inspection.max_response_header_bytes")
			}
			inspection.MaxResponseHeaderBytes = &value
		}
		if ip.MaxConcurrentEvaluations != nil {
			value := *ip.MaxConcurrentEvaluations
			if value < 0 || value > 1024 {
				return "", fmt.Errorf("global_set: inspection.max_concurrent_evaluations must be 0 (auto) or between 1 and 1024")
			}
			if inspection.MaxConcurrentEvaluations != value {
				changed = append(changed, "inspection.max_concurrent_evaluations")
			}
			inspection.MaxConcurrentEvaluations = value
		}
		if ip.EvaluationQueueTimeout != nil {
			var value config.Duration
			if err := value.UnmarshalText([]byte(strings.TrimSpace(*ip.EvaluationQueueTimeout))); err != nil {
				return "", fmt.Errorf("global_set: inspection.evaluation_queue_timeout: %w", err)
			}
			if value < 0 || value > config.Duration(10*time.Second) {
				return "", fmt.Errorf("global_set: inspection.evaluation_queue_timeout must be between 0s and 10s")
			}
			if inspection.EvaluationQueueTimeout == nil || *inspection.EvaluationQueueTimeout != value {
				changed = append(changed, "inspection.evaluation_queue_timeout")
			}
			inspection.EvaluationQueueTimeout = &value
		}
		if ip.BodyTimeout != nil {
			var value config.Duration
			if err := value.UnmarshalText([]byte(strings.TrimSpace(*ip.BodyTimeout))); err != nil {
				return "", fmt.Errorf("global_set: inspection.body_timeout: %w", err)
			}
			if value < 0 {
				return "", fmt.Errorf("global_set: inspection.body_timeout must not be negative")
			}
			if inspection.BodyTimeout == nil || *inspection.BodyTimeout != value {
				changed = append(changed, "inspection.body_timeout")
			}
			inspection.BodyTimeout = &value
		}
		next.Inspection = inspection
	}

	c.Global = next
	return summarizeChangedFields("global", changed), nil
}

func applyCompressionSet(c *config.Config, p *compressionPatch) (string, error) {
	if p == nil {
		return "", fmt.Errorf("compression_set: compression payload is required")
	}
	if !hasCompressionFields(p) {
		return "", fmt.Errorf("compression_set: at least one field is required")
	}

	before := canonicalCompression(c.Compression)
	next := c.Compression

	if p.Enabled != nil {
		next.Enabled = config.Bool(*p.Enabled)
	}
	if p.Encoders != nil {
		if err := validateCompressionEncoders(*p.Encoders); err != nil {
			return "", fmt.Errorf("compression_set: encoders: %w", err)
		}
		next.Encoders = append([]string(nil), (*p.Encoders)...)
	}
	if p.Level != nil {
		if *p.Level < 0 || *p.Level > 11 {
			return "", fmt.Errorf("compression_set: level must be between 0 and 11")
		}
		next.Level = *p.Level
	}
	if p.MinSize != nil {
		var value config.Size
		if err := value.UnmarshalText([]byte(*p.MinSize)); err != nil {
			return "", fmt.Errorf("compression_set: min_size: %w", err)
		}
		next.MinSize = value
	}
	if p.Types != nil {
		if err := validateCompressionTypes(*p.Types); err != nil {
			return "", fmt.Errorf("compression_set: types: %w", err)
		}
		next.Types = append([]string(nil), (*p.Types)...)
	}
	if p.Precompressed != nil {
		next.Precompressed = *p.Precompressed
	}

	// Enabling must not activate invalid dormant settings. Defaults are resolved
	// exactly as config.Parse resolves them, while build-tag availability remains
	// the authoritative runtime preflight performed after the complete batch.
	after := canonicalCompression(next)
	if after.IsEnabled() {
		if err := validateCompressionEncoders(after.Encoders); err != nil {
			return "", fmt.Errorf("compression_set: encoders: %w", err)
		}
		if after.Level < 0 || after.Level > 11 {
			return "", fmt.Errorf("compression_set: level must be between 0 and 11")
		}
		if err := validateCompressionTypes(after.Types); err != nil {
			return "", fmt.Errorf("compression_set: types: %w", err)
		}
	}

	changed := make([]string, 0, 6)
	if p.Enabled != nil && before.IsEnabled() != after.IsEnabled() {
		changed = append(changed, "enabled")
	}
	if p.Encoders != nil && !slices.Equal(before.Encoders, after.Encoders) {
		changed = append(changed, "encoders")
	}
	if p.Level != nil && before.Level != after.Level {
		changed = append(changed, "level")
	}
	if p.MinSize != nil && before.MinSize != after.MinSize {
		changed = append(changed, "min_size")
	}
	if p.Types != nil && !slices.Equal(before.Types, after.Types) {
		changed = append(changed, "types")
	}
	if p.Precompressed != nil && before.Precompressed != after.Precompressed {
		changed = append(changed, "precompressed")
	}

	c.Compression = next
	return summarizeChangedFields("compression", changed), nil
}

func applyGlobalRateLimitSet(c *config.Config, p *rateLimitPatch) (string, error) {
	if p == nil {
		return "", fmt.Errorf("rate_limit_global_set: rate_limit payload is required")
	}
	if !hasRateLimitFields(p) {
		return "", fmt.Errorf("rate_limit_global_set: at least one field is required")
	}

	before := canonicalRateLimit(c.RateLimit)
	next := c.RateLimit

	if p.Enabled != nil {
		next.Enabled = *p.Enabled
	}
	if p.Key != nil {
		value := strings.TrimSpace(*p.Key)
		if !config.ValidRateKey(value) {
			return "", fmt.Errorf("rate_limit_global_set: invalid key %q", value)
		}
		next.Key = value
	}
	if p.Rate != nil {
		if *p.Rate < 0 {
			return "", fmt.Errorf("rate_limit_global_set: rate must be >= 0")
		}
		next.Rate = *p.Rate
	}
	if p.Burst != nil {
		if *p.Burst < 0 {
			return "", fmt.Errorf("rate_limit_global_set: burst must be >= 0")
		}
		next.Burst = *p.Burst
	}
	if p.MaxConns != nil {
		if *p.MaxConns < 0 {
			return "", fmt.Errorf("rate_limit_global_set: max_conns must be >= 0")
		}
		next.MaxConns = *p.MaxConns
	}

	after := canonicalRateLimit(next)
	if after.Enabled {
		if after.Rate <= 0 {
			return "", fmt.Errorf("rate_limit_global_set: enabled policy requires rate > 0")
		}
		if after.Burst < after.Rate {
			return "", fmt.Errorf("rate_limit_global_set: burst (%d) must be >= rate (%d)", after.Burst, after.Rate)
		}
		if !config.ValidRateKey(after.Key) {
			return "", fmt.Errorf("rate_limit_global_set: invalid key %q", after.Key)
		}
	}

	changed := make([]string, 0, 5)
	if p.Enabled != nil && before.Enabled != after.Enabled {
		changed = append(changed, "enabled")
	}
	if p.Key != nil && before.Key != after.Key {
		changed = append(changed, "key")
	}
	if p.Rate != nil && before.Rate != after.Rate {
		changed = append(changed, "rate")
	}
	if p.Burst != nil && before.Burst != after.Burst {
		changed = append(changed, "burst")
	}
	if p.MaxConns != nil && before.MaxConns != after.MaxConns {
		changed = append(changed, "max_conns")
	}

	c.RateLimit = next
	return summarizeChangedFields("rate limit", changed), nil
}

func applyDownloadPacingSet(c *config.Config, p *downloadPacingPatch) (string, error) {
	if p == nil || (p.Enabled == nil && p.RateBytesPerSecond == nil && p.BurstBytes == nil && p.LendUnusedCapacity == nil) {
		return "", fmt.Errorf("download_pacing_set: at least one field is required")
	}
	var before config.DownloadPacingConfig
	if c.DownloadPacing != nil {
		before = *c.DownloadPacing
	}
	next := before
	if p.Enabled != nil {
		next.Enabled = *p.Enabled
	}
	if p.RateBytesPerSecond != nil {
		next.RateBytesPerSecond = *p.RateBytesPerSecond
	}
	if p.BurstBytes != nil {
		next.BurstBytes = *p.BurstBytes
	}
	if p.LendUnusedCapacity != nil {
		next.LendUnusedCapacity = *p.LendUnusedCapacity
	}
	if next.RateBytesPerSecond < 0 || next.RateBytesPerSecond > downloadbudget.MaxRate {
		return "", fmt.Errorf("download_pacing_set: rate_bytes_per_second must be between 0 and %d", downloadbudget.MaxRate)
	}
	if next.BurstBytes < 0 || next.BurstBytes > downloadbudget.MaxBurst ||
		(next.BurstBytes > 0 && next.BurstBytes < downloadbudget.MaxChunk) {
		return "", fmt.Errorf("download_pacing_set: burst_bytes must be 0 or between %d and %d", downloadbudget.MaxChunk, downloadbudget.MaxBurst)
	}
	if next.Enabled && (next.RateBytesPerSecond == 0 || next.BurstBytes == 0) {
		return "", fmt.Errorf("download_pacing_set: enabled policy requires a positive rate and burst")
	}
	var changed []string
	if before.Enabled != next.Enabled {
		changed = append(changed, "enabled")
	}
	if before.RateBytesPerSecond != next.RateBytesPerSecond {
		changed = append(changed, "rate_bytes_per_second")
	}
	if before.BurstBytes != next.BurstBytes {
		changed = append(changed, "burst_bytes")
	}
	if before.LendUnusedCapacity != next.LendUnusedCapacity {
		changed = append(changed, "lend_unused_capacity")
	}
	if c.DownloadPacing != nil || len(changed) != 0 {
		c.DownloadPacing = &next
	}
	return summarizeChangedFields("download pacing", changed), nil
}

func applyPacingSubpoolSet(c *config.Config, download bool, rawName string, p *pacingSubpoolPatch) (string, error) {
	direction := "upload"
	var pools map[string]config.PacingSubpoolConfig
	if download {
		direction = "download"
		if c.DownloadPacing == nil {
			return "", fmt.Errorf("download_pacing_subpool_set: download_pacing policy is required")
		}
		pools = c.DownloadPacing.Subpools
	} else {
		if c.UploadPacing == nil {
			return "", fmt.Errorf("upload_pacing_subpool_set: upload_pacing policy is required")
		}
		pools = c.UploadPacing.Subpools
	}
	op := direction + "_pacing_subpool_set"
	name := strings.TrimSpace(rawName)
	if name == "" {
		return "", fmt.Errorf("%s: subpool_name is required", op)
	}
	if p == nil || (p.RateBytesPerSecond == nil && p.BurstBytes == nil && p.ReservedRateBytesPerSecond == nil) {
		return "", fmt.Errorf("%s: at least one subpool field is required", op)
	}
	before, exists := pools[name]
	next := before
	if p.RateBytesPerSecond != nil {
		next.RateBytesPerSecond = *p.RateBytesPerSecond
	}
	if p.BurstBytes != nil {
		next.BurstBytes = *p.BurstBytes
	}
	if p.ReservedRateBytesPerSecond != nil {
		next.ReservedRateBytesPerSecond = *p.ReservedRateBytesPerSecond
	}
	// Parent/child relationships are validated on the completed batch.
	if next.RateBytesPerSecond < 0 || next.RateBytesPerSecond > downloadbudget.MaxRate {
		return "", fmt.Errorf("%s: rate_bytes_per_second must be between 0 and %d", op, downloadbudget.MaxRate)
	}
	if next.BurstBytes < 0 || next.BurstBytes > downloadbudget.MaxBurst {
		return "", fmt.Errorf("%s: burst_bytes must be between 0 and %d", op, downloadbudget.MaxBurst)
	}
	if next.ReservedRateBytesPerSecond < 0 || next.ReservedRateBytesPerSecond > downloadbudget.MaxRate {
		return "", fmt.Errorf("%s: reserved_rate_bytes_per_second must be between 0 and %d", op, downloadbudget.MaxRate)
	}
	if pools == nil {
		pools = make(map[string]config.PacingSubpoolConfig)
	}
	pools[name] = next
	if download {
		c.DownloadPacing.Subpools = pools
	} else {
		c.UploadPacing.Subpools = pools
	}
	if !exists {
		return fmt.Sprintf("%s pacing subpool %q added", direction, name), nil
	}
	return fmt.Sprintf("%s pacing subpool %q updated", direction, name), nil
}

func removePacingSubpool(c *config.Config, download bool, rawName string) (string, error) {
	direction := "upload"
	op := "upload_pacing_subpool_remove"
	name := strings.TrimSpace(rawName)
	if download {
		direction, op = "download", "download_pacing_subpool_remove"
	}
	if name == "" {
		return "", fmt.Errorf("%s: subpool_name is required", op)
	}
	if download {
		if c.DownloadPacing == nil {
			return "", fmt.Errorf("%s: download_pacing policy is not configured", op)
		}
		if _, ok := c.DownloadPacing.Subpools[name]; !ok {
			return "", fmt.Errorf("%s: subpool %q does not exist", op, name)
		}
		delete(c.DownloadPacing.Subpools, name)
	} else {
		if c.UploadPacing == nil {
			return "", fmt.Errorf("%s: upload_pacing policy is not configured", op)
		}
		if _, ok := c.UploadPacing.Subpools[name]; !ok {
			return "", fmt.Errorf("%s: subpool %q does not exist", op, name)
		}
		delete(c.UploadPacing.Subpools, name)
	}
	return fmt.Sprintf("%s pacing subpool %q removed", direction, name), nil
}

func renamePacingSubpool(c *config.Config, req patchRequest) (string, error) {
	old, next := strings.TrimSpace(req.SubpoolName), strings.TrimSpace(req.NewSubpoolName)
	if !downloadbudget.ValidSubpoolName(old) || !downloadbudget.ValidSubpoolName(next) || old == next {
		return "", fmt.Errorf("%s: subpool_name and new_subpool_name must be distinct valid pool names", req.Op)
	}
	download := req.Op == "download_pacing_subpool_rename"
	var pools map[string]config.PacingSubpoolConfig
	switch {
	case download && c.DownloadPacing != nil:
		pools = c.DownloadPacing.Subpools
	case !download && c.UploadPacing != nil:
		pools = c.UploadPacing.Subpools
	}
	pool, exists := pools[old]
	if !exists {
		return "", fmt.Errorf("%s: subpool %q does not exist", req.Op, old)
	}
	if _, exists := pools[next]; exists {
		return "", fmt.Errorf("%s: subpool %q already exists", req.Op, next)
	}
	pools[next] = pool
	delete(pools, old)
	bindings := 0
	for si := range c.Servers {
		for li := range c.Servers[si].Locations {
			loc := &c.Servers[si].Locations[li]
			binding := &loc.UploadPacingSubpool
			if download {
				binding = &loc.DownloadPacingSubpool
			}
			if *binding == old {
				*binding = next
				bindings++
			}
		}
	}
	return fmt.Sprintf("pacing subpool %q renamed to %q (%d route bindings updated)", old, next, bindings), nil
}

// applyUploadPacingTimers sets a route's upload timer overrides. They apply to
// requests selected after publication; validation bounds them like the global timers and
// requires the route to opt a method in.
func applyUploadPacingTimers(srv *config.ServerConfig, loc *config.LocationConfig, p *uploadPacingTimersPatch) (string, error) {
	const op = "location_set_upload_pacing_timers"
	if p == nil || (p.AdmissionTimeout == nil && p.ReadStallTimeout == nil && p.MaxDuration == nil) {
		return "", fmt.Errorf("%s: at least one of upload_pacing_timers.admission_timeout, read_stall_timeout or max_duration is required", op)
	}
	next := *loc
	fields := []struct {
		name string
		in   *string
		out  *config.Duration
	}{
		{"upload_admission_timeout", p.AdmissionTimeout, &next.UploadAdmissionTimeout},
		{"upload_read_stall_timeout", p.ReadStallTimeout, &next.UploadReadStallTimeout},
		{"upload_max_duration", p.MaxDuration, &next.UploadMaxDuration},
	}
	var changed []string
	for _, f := range fields {
		if f.in == nil {
			continue
		}
		var v time.Duration
		if s := strings.TrimSpace(*f.in); s != "" {
			parsed, err := time.ParseDuration(s)
			if err != nil {
				return "", fmt.Errorf("%s: %s: %w", op, f.name, err)
			}
			v = parsed
		}
		*f.out = config.Duration(v)
		value := "inherit"
		if v != 0 {
			value = v.String()
		}
		changed = append(changed, f.name+"="+value)
	}
	if errs := config.ValidateUploadPacingOverrides(next, "route"); len(errs) != 0 {
		return "", fmt.Errorf("%s: %w", op, errs[0])
	}
	*loc = next
	return fmt.Sprintf("route %s%s upload pacing timers %s", srv.Listen, loc.Match.Path, strings.Join(changed, ", ")), nil
}

func applyUploadPacingSet(c *config.Config, p *uploadPacingPatch) (string, error) {
	if p == nil || (p.Enabled == nil && p.RateBytesPerSecond == nil && p.BurstBytes == nil &&
		p.LendUnusedCapacity == nil && p.AdmissionTimeout == nil && p.ReadStallTimeout == nil && p.MaxUploadDuration == nil) {
		return "", fmt.Errorf("upload_pacing_set: at least one field is required")
	}
	var before config.UploadPacingConfig
	if c.UploadPacing != nil {
		before = *c.UploadPacing
	}
	next := before
	if p.Enabled != nil {
		next.Enabled = *p.Enabled
	}
	if p.RateBytesPerSecond != nil {
		next.RateBytesPerSecond = *p.RateBytesPerSecond
	}
	if p.BurstBytes != nil {
		next.BurstBytes = *p.BurstBytes
	}
	if p.LendUnusedCapacity != nil {
		next.LendUnusedCapacity = *p.LendUnusedCapacity
	}
	durations := []struct {
		name string
		in   *string
		out  *config.Duration
	}{
		{"admission_timeout", p.AdmissionTimeout, &next.AdmissionTimeout},
		{"read_stall_timeout", p.ReadStallTimeout, &next.ReadStallTimeout},
		{"max_upload_duration", p.MaxUploadDuration, &next.MaxUploadDuration},
	}
	for _, d := range durations {
		if d.in == nil {
			continue
		}
		if strings.TrimSpace(*d.in) == "" {
			*d.out = 0
			continue
		}
		v, err := time.ParseDuration(*d.in)
		if err != nil {
			return "", fmt.Errorf("upload_pacing_set: %s: %w", d.name, err)
		}
		*d.out = config.Duration(v)
	}
	fields := next
	fields.Subpools = nil
	if errs := config.ValidateUploadPacing(&fields); len(errs) != 0 {
		return "", fmt.Errorf("upload_pacing_set: %w", errs[0])
	}
	var changed []string
	if before.Enabled != next.Enabled {
		changed = append(changed, "enabled")
	}
	if before.RateBytesPerSecond != next.RateBytesPerSecond {
		changed = append(changed, "rate_bytes_per_second")
	}
	if before.BurstBytes != next.BurstBytes {
		changed = append(changed, "burst_bytes")
	}
	if before.LendUnusedCapacity != next.LendUnusedCapacity {
		changed = append(changed, "lend_unused_capacity")
	}
	if before.AdmissionTimeout != next.AdmissionTimeout {
		changed = append(changed, "admission_timeout")
	}
	if before.ReadStallTimeout != next.ReadStallTimeout {
		changed = append(changed, "read_stall_timeout")
	}
	if before.MaxUploadDuration != next.MaxUploadDuration {
		changed = append(changed, "max_upload_duration")
	}
	if c.UploadPacing != nil || len(changed) != 0 {
		c.UploadPacing = &next
	}
	return summarizeChangedFields("upload pacing", changed), nil
}

func hasGlobalFields(p *globalPatch) bool {
	return p.WorkerThreads != nil || p.LogLevel != nil || p.LogFormat != nil ||
		p.ShutdownTimeout != nil || p.ReloadTimeout != nil || p.RedactMinSecretLength != nil ||
		p.Inspection != nil && hasInspectionFields(p.Inspection)
}

func hasInspectionFields(p *inspectionPatch) bool {
	return p != nil && (p.Mode != nil || p.MaxBufferedBytes != nil || p.MaxGuestCapacityBytes != nil ||
		p.MaxResponseHeaderBytes != nil || p.MaxConcurrentEvaluations != nil ||
		p.EvaluationQueueTimeout != nil || p.BodyTimeout != nil)
}

func hasCompressionFields(p *compressionPatch) bool {
	return p.Enabled != nil || p.Encoders != nil || p.Level != nil ||
		p.MinSize != nil || p.Types != nil || p.Precompressed != nil
}

func hasRateLimitFields(p *rateLimitPatch) bool {
	return p.Enabled != nil || p.Key != nil || p.Rate != nil || p.Burst != nil || p.MaxConns != nil
}

func summarizeChangedFields(scope string, changed []string) string {
	if len(changed) == 0 {
		return scope + " fields changed: none"
	}
	return scope + " fields changed: " + strings.Join(changed, ", ")
}

func canonicalWorkerThreads(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "auto" {
		return value, nil
	}
	if value == "" || value[0] < '1' || value[0] > '9' {
		return "", fmt.Errorf("expected auto or a positive integer")
	}
	for _, r := range value[1:] {
		if r < '0' || r > '9' {
			return "", fmt.Errorf("expected auto or a positive integer")
		}
	}
	n, err := strconv.Atoi(value)
	if err != nil || n <= 0 {
		return "", fmt.Errorf("expected auto or a positive integer")
	}
	return value, nil
}

func positiveDuration(name, raw string) (config.Duration, error) {
	var value config.Duration
	if err := value.UnmarshalText([]byte(raw)); err != nil {
		return 0, fmt.Errorf("%s: %w", name, err)
	}
	if value.Std() <= 0 {
		return 0, fmt.Errorf("%s must be a positive duration", name)
	}
	return value, nil
}

func validateCompressionEncoders(values []string) error {
	for _, value := range values {
		if strings.TrimSpace(value) != value || value == "" {
			return fmt.Errorf("encoder entries must be non-empty canonical names")
		}
		switch value {
		case "gzip", "br", "zstd":
		default:
			return fmt.Errorf("invalid encoder %q (want gzip|br|zstd)", value)
		}
	}
	return nil
}

func validateCompressionTypes(values []string) error {
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("MIME type entries must be non-empty")
		}
	}
	return nil
}

func canonicalCompression(in config.CompressionConfig) config.CompressionConfig {
	out := in
	out.Encoders = append([]string(nil), in.Encoders...)
	out.Types = append([]string(nil), in.Types...)
	if in.Enabled == nil {
		enabled := len(in.Encoders) > 0 || len(in.Types) > 0 || in.MinSize > 0 || in.Level != 0 || in.Precompressed
		out.Enabled = config.Bool(enabled)
	} else {
		out.Enabled = config.Bool(*in.Enabled)
	}
	if out.IsEnabled() {
		if len(out.Encoders) == 0 {
			out.Encoders = []string{"gzip"}
		}
		if out.MinSize == 0 {
			out.MinSize = config.Size(1 << 10)
		}
		if len(out.Types) == 0 {
			out.Types = config.DefaultCompressionTypes()
		}
	}
	return out
}

func canonicalRateLimit(in config.RateLimitConfig) config.RateLimitConfig {
	out := in
	if out.Enabled {
		if out.Key == "" {
			out.Key = "ip"
		}
		if out.Burst == 0 {
			out.Burst = out.Rate
		}
	}
	return out
}
