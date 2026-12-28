// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"jul/internal/config"
	"jul/internal/lifecycle"
)

func parseIssue81Config(t *testing.T, raw string) *config.Config {
	t.Helper()
	cfg, err := config.Parse([]byte(raw))
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	return cfg
}

func TestIssue81TrafficProjectionRoundTripsDormantValues(t *testing.T) {
	cfg := parseIssue81Config(t, `
[global]
worker_threads = "7"
log_level = "debug"
log_format = "json"
shutdown_timeout = "41s"
reload_timeout = "17s"
redact_min_secret_length = 9

[compression]
enabled = false
encoders = ["zstd", "gzip"]
level = 6
min_size = "3k"
types = ["application/json", "text/plain"]
precompressed = true

[rate_limit]
enabled = false
key = "header:X-Tenant"
rate = 23
burst = 31
max_conns = 19

[download_pacing]
enabled = false
rate_bytes_per_second = 262144
burst_bytes = 65536

[cache]
enabled = false
memory_max_size = "73m"
disk_path = "/var/lib/jul/cache"
disk_max_size = "5g"
max_entry_size = "256m"
default_ttl = "71s"
stale_while_revalidate = "13s"
stale_if_error = "29s"
lock = true
lock_timeout = "7s"
range_enabled = true
max_ranges = 4
tag_headers = ["Cache-Tag", "Surrogate-Key"]
strip_tag_headers = true

[[servers]]
listen = "127.0.0.1:8080"
client_max_body_size = "17m"
read_timeout = "21s"
write_timeout = "22s"
idle_timeout = "91s"

[[servers.locations]]
root = "."
[servers.locations.match]
type = "prefix"
path = "/"
`)

	got := projectIssue81TrafficControls(cfg)
	if got.Global == nil || got.Global.WorkerThreads != "7" || got.Global.LogFormat != "json" {
		t.Fatalf("global projection mismatch: %#v", got.Global)
	}
	if got.Compression == nil || got.Compression.Enabled || got.Compression.Level != 6 ||
		got.Compression.MinSize != "3k" || !got.Compression.Precompressed ||
		len(got.Compression.Encoders) != 2 || len(got.Compression.Types) != 2 {
		t.Fatalf("compression projection dropped dormant values: %#v", got.Compression)
	}
	if got.RateLimit == nil || got.RateLimit.Enabled || got.RateLimit.MaxConns != 19 ||
		got.RateLimit.Key != "header:X-Tenant" || got.RateLimit.Rate != 23 || got.RateLimit.Burst != 31 {
		t.Fatalf("global rate-limit projection dropped dormant values: %#v", got.RateLimit)
	}
	if got.DownloadPacing.Enabled || got.DownloadPacing.RateBytesPerSecond != 262144 || got.DownloadPacing.BurstBytes != 65536 {
		t.Fatalf("download pacing projection dropped dormant values: %#v", got.DownloadPacing)
	}
	if got.Cache == nil || got.Cache.Enabled || got.Cache.MemoryMaxSize != "73m" ||
		got.Cache.MemoryMax != "73m" || got.Cache.DiskPath != "/var/lib/jul/cache" ||
		got.Cache.DiskMaxSize != "5g" || got.Cache.MaxEntrySize != "256m" || got.Cache.DefaultTTL != "1m11s" ||
		got.Cache.StaleWhileRevalidate != "13s" || got.Cache.StaleIfError != "29s" ||
		!got.Cache.Lock || got.Cache.LockTimeout != "7s" ||
		!got.Cache.RangeEnabled || got.Cache.MaxRanges != 4 ||
		len(got.Cache.TagHeaders) != 2 || !got.Cache.StripTagHeaders {
		t.Fatalf("cache projection is incomplete: %#v", got.Cache)
	}

	servers := got.Servers
	if len(servers) != 1 {
		t.Fatalf("servers=%d want 1", len(servers))
	}
	if servers[0].ClientMaxBodySize != "17m" || servers[0].ReadTimeout != "21s" ||
		servers[0].WriteTimeout != "22s" || servers[0].IdleTimeout != "1m31s" {
		t.Fatalf("server limits projection mismatch: %#v", servers[0])
	}

	encoded, err := json.Marshal(got.Global)
	if err != nil {
		t.Fatalf("marshal projection: %v", err)
	}
	text := string(encoded)
	for _, forbidden := range []string{"access_log\"", "error_log\"", "token", "credential", "secret:"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("projection leaked forbidden field/value %q: %s", forbidden, text)
		}
	}
}

func TestDownloadPacingProjectionAndDiff(t *testing.T) {
	before := issue80BaseConfig()
	after := issue80BaseConfig()
	after.DownloadPacing = &config.DownloadPacingConfig{RateBytesPerSecond: 262144, BurstBytes: 65536}
	if got := projectIssue81TrafficControls(before).DownloadPacing; !got.Available || got.Enabled ||
		got.RateBytesPerSecond != 0 || got.BurstBytes != 0 || len(got.Subpools) != 0 {
		t.Fatalf("omitted pacing projection = %#v", got)
	}
	diff := diffConfigs(before, after)
	var found, explained bool
	for _, change := range diff.Modifications {
		if change.Kind == "download_pacing" && strings.Contains(change.After, "262144 bytes/s") {
			found = true
		}
	}
	for _, explanation := range diff.Explanations {
		if explanation.Code == "download_pacing.accounting" && strings.Contains(explanation.Message, "not network emission") {
			explained = true
		}
	}
	if !found || !explained {
		t.Fatalf("missing pacing change or accounting explanation: %#v", diff)
	}
}

func TestDownloadPacingPreviewTransferTime(t *testing.T) {
	tests := []struct {
		name        string
		policy      config.DownloadPacingConfig
		wantMessage string
	}{
		{"enabled", config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 262144, BurstBytes: 65536}, "4096.0 seconds"},
		{"disabled", config.DownloadPacingConfig{RateBytesPerSecond: 262144, BurstBytes: 65536}, ""},
		{"invalid rate", config.DownloadPacingConfig{Enabled: true, BurstBytes: 65536}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before, after := issue80BaseConfig(), issue80BaseConfig()
			after.DownloadPacing = &tt.policy
			var message string
			for _, explanation := range diffConfigs(before, after).Explanations {
				if explanation.Code == "download_pacing.transfer_time" {
					message = explanation.Message
				}
			}
			if tt.wantMessage == "" && message != "" || tt.wantMessage != "" && !strings.Contains(message, tt.wantMessage) {
				t.Fatalf("transfer time explanation = %q, want %q", message, tt.wantMessage)
			}
		})
	}
}

func TestDownloadPacingPreviewWarnsAboutPublicationFence(t *testing.T) {
	tests := []struct {
		name      string
		before    config.DownloadPacingConfig
		after     config.DownloadPacingConfig
		wantFence bool
		wantDrain bool
	}{
		{"enable", config.DownloadPacingConfig{}, config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536}, true, true},
		{"rate change", config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536}, config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 200, BurstBytes: 65536}, false, false},
		{"burst change", config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536}, config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 100, BurstBytes: 131072}, false, false},
		{"disable", config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536}, config.DownloadPacingConfig{RateBytesPerSecond: 100, BurstBytes: 65536}, true, false},
		{"disabled edit", config.DownloadPacingConfig{RateBytesPerSecond: 100, BurstBytes: 65536}, config.DownloadPacingConfig{RateBytesPerSecond: 200, BurstBytes: 65536}, false, false},
		{"unchanged", config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536}, config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536}, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before, after := issue80BaseConfig(), issue80BaseConfig()
			before.DownloadPacing, after.DownloadPacing = &tt.before, &tt.after
			diff := diffConfigsWithEffectiveCutover(before, after, before, after, "")
			warnings := strings.Join(diff.Warnings, " ")
			if got := strings.Contains(warnings, "serving-listener"); got != tt.wantFence {
				t.Fatalf("publication warning = %v, want %v: %s", got, tt.wantFence, warnings)
			}
			if got := strings.Contains(warnings, "existing unpaced requests"); got != tt.wantDrain {
				t.Fatalf("drain warning = %v, want %v: %s", got, tt.wantDrain, warnings)
			}
			if tt.name == "rate change" {
				var tuning ConfigExplanation
				for _, explanation := range diff.Explanations {
					if explanation.Code == "download_pacing.live_tuning" {
						tuning = explanation
					}
				}
				if !strings.Contains(tuning.Message, "externally loaded inputs are unchanged") ||
					!strings.Contains(tuning.NextAction, "503") {
					t.Fatalf("tuning preview omitted conditional admission or refusal: %+v", tuning)
				}
			}
		})
	}
	before, after := issue80BaseConfig(), issue80BaseConfig()
	before.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536}
	after.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 200, BurstBytes: 65536}
	after.Servers[0].Locations[0].ProxyPass = "http://127.0.0.1:9001"
	warnings := strings.Join(diffConfigs(before, after).Warnings, " ")
	if !strings.Contains(warnings, "serving-listener") {
		t.Fatalf("mixed policy and route change missed the fence warning: %s", warnings)
	}

	for _, tt := range []struct {
		name      string
		enabled   bool
		change    func(*config.Config)
		wantFence bool
		wantDrain bool
	}{
		{
			name:    "enabled backend change with unchanged eligibility",
			enabled: true,
			change: func(c *config.Config) {
				c.Servers[0].Locations[0].ProxyPass = "http://127.0.0.1:9001"
			},
			wantFence: true,
		},
		{
			name:    "enabled POST eligibility change",
			enabled: true,
			change: func(c *config.Config) {
				c.Servers[0].Locations[0].DownloadPacingPost = true
			},
			wantFence: true,
			wantDrain: true,
		},
		{
			name: "disabled POST eligibility change",
			change: func(c *config.Config) {
				c.Servers[0].Locations[0].DownloadPacingPost = true
			},
		},
		{
			name: "disabled unrelated backend change",
			change: func(c *config.Config) {
				c.Servers[0].Locations[0].ProxyPass = "http://127.0.0.1:9001"
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			before := issue80BaseConfig()
			before.DownloadPacing = &config.DownloadPacingConfig{
				Enabled: tt.enabled, RateBytesPerSecond: 100, BurstBytes: 65536,
			}
			before, err := before.Clone()
			if err != nil {
				t.Fatal(err)
			}
			after, err := before.Clone()
			if err != nil {
				t.Fatal(err)
			}
			tt.change(after)
			warnings := strings.Join(diffConfigsWithEffectiveCutover(before, after, before, after, "").Warnings, " ")
			if got := strings.Contains(warnings, "serving-listener"); got != tt.wantFence {
				t.Fatalf("publication warning = %t, want %t: %s", got, tt.wantFence, warnings)
			}
			if got := strings.Contains(warnings, "existing unpaced requests"); got != tt.wantDrain {
				t.Fatalf("drain warning = %t, want %t: %s", got, tt.wantDrain, warnings)
			}
		})
	}
}

func TestDownloadPacingPreviewUsesServingPolicy(t *testing.T) {
	source := issue80BaseConfig()
	source.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536}
	serving := issue80BaseConfig()
	raw, err := config.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	assessment, err := previewRawCandidate(context.Background(), source, serving, lifecycle.Live{}, "base", raw)
	if err != nil {
		t.Fatal(err)
	}
	if warnings := strings.Join(assessment.Diff.Warnings, " "); !strings.Contains(warnings, "existing unpaced requests") {
		t.Fatalf("raw preview missed enablement from serving policy: %s", warnings)
	}
	batch, err := executePatchBatch(context.Background(), patchBatchBaseline{Config: source, Effective: serving}, "", []patchRequest{{
		Op: "download_pacing_set", DownloadPacing: &downloadPacingPatch{Enabled: ptr(true)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if warnings := strings.Join(batch.Diff.Warnings, " "); !strings.Contains(warnings, "existing unpaced requests") {
		t.Fatalf("typed preview missed enablement from serving policy: %s", warnings)
	}
	unchanged := diffConfigsWithEffectiveCutover(serving, source, source, source, "")
	if warnings := strings.Join(unchanged.Warnings, " "); strings.Contains(warnings, "serving-listener") {
		t.Fatalf("unchanged serving policy invented a fence: %s", warnings)
	}
	disabled := diffConfigsWithEffectiveCutover(serving, serving, source, serving, "")
	if warnings := strings.Join(disabled.Warnings, " "); !strings.Contains(warnings, "serving-listener") {
		t.Fatalf("preview missed disablement from serving policy: %s", warnings)
	}
	unknown := diffConfigsWithEffectiveCutover(source, source, nil, source, "")
	if warnings := strings.Join(unknown.Warnings, " "); !strings.Contains(warnings, "serving policy is unavailable") {
		t.Fatalf("missing serving policy was not reported: %s", warnings)
	}
	normalized, err := source.Clone()
	if err != nil {
		t.Fatal(err)
	}
	next, err := normalized.Clone()
	if err != nil {
		t.Fatal(err)
	}
	next.DownloadPacing.RateBytesPerSecond++
	differentServing, err := normalized.Clone()
	if err != nil {
		t.Fatal(err)
	}
	differentServing.Servers[0].Locations[0].ProxyPass = "http://127.0.0.1:9001"
	mixed := diffConfigsWithEffectiveCutover(normalized, next, differentServing, next, "")
	if warnings := strings.Join(mixed.Warnings, " "); !strings.Contains(warnings, "serving-listener") {
		t.Fatalf("effective mixed change missed fence warning: %s", warnings)
	}
	for _, explanation := range mixed.Explanations {
		if explanation.Code == "download_pacing.live_tuning" {
			t.Fatal("source-only comparison invented a live-tuning explanation")
		}
	}
}

func TestDownloadPacingPatchPreservesValuesAndValidation(t *testing.T) {
	c := issue80BaseConfig()
	op := patchRequest{Op: "download_pacing_set", DownloadPacing: &downloadPacingPatch{
		RateBytesPerSecond: ptr(int64(262144)), BurstBytes: ptr(int64(65536)),
	}}
	preview, err := executePatchBatch(context.Background(), patchBatchBaseline{Config: issue80BaseConfig()}, "", []patchRequest{op})
	if err != nil || !preview.Valid || preview.CandidateConfig.DownloadPacing == nil ||
		preview.CandidateConfig.DownloadPacing.RateBytesPerSecond != 262144 {
		t.Fatalf("disabled pacing preview: result=%+v error=%v", preview, err)
	}

	if _, err := applyPatch(c, op); err != nil {
		t.Fatal(err)
	}
	if _, err := applyPatch(c, patchRequest{Op: op.Op, DownloadPacing: &downloadPacingPatch{Enabled: ptr(false)}}); err != nil {
		t.Fatal(err)
	}
	before := *c.DownloadPacing
	for _, invalid := range []*downloadPacingPatch{
		nil, {}, {RateBytesPerSecond: ptr(int64(-1))}, {BurstBytes: ptr(int64(1))},
	} {
		if _, err := applyPatch(c, patchRequest{Op: op.Op, DownloadPacing: invalid}); err == nil {
			t.Fatalf("accepted invalid pacing patch: %#v", invalid)
		}
		if !reflect.DeepEqual(*c.DownloadPacing, before) {
			t.Fatalf("rejected patch changed config: %#v", c.DownloadPacing)
		}
	}
	result, err := executePatchBatch(context.Background(), patchBatchBaseline{Config: c}, "", []patchRequest{{
		Op: op.Op, DownloadPacing: &downloadPacingPatch{Enabled: ptr(true)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Valid || result.CandidateConfig.DownloadPacing == nil || !result.CandidateConfig.DownloadPacing.Enabled {
		t.Fatal("valid pacing enablement did not pass configuration validation")
	}
	diff := diffConfigs(c, result.CandidateConfig)
	if !strings.Contains(strings.Join(diff.Warnings, " "), "existing unpaced requests") {
		t.Fatal("enable preview did not warn about draining unpaced requests")
	}
}

func TestDownloadPacingPostRoutePatchAndPreview(t *testing.T) {
	cfg := issue80BaseConfig()
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536}
	id := "r-abcdefghijklmnopqrstuvwxyz"
	cfg.Servers[0].Locations[0].RouteID = &id
	op := patchRequest{Op: "location_set_download_pacing_post", RouteID: &id, Enabled: ptr(true)}
	result, err := executePatchBatch(context.Background(), patchBatchBaseline{Config: cfg, Effective: cfg}, "", []patchRequest{op})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Valid || !result.CandidateConfig.Servers[0].Locations[0].DownloadPacingPost ||
		len(result.OperationSummaries) != 1 || result.OperationSummaries[0].ResourceID != id {
		t.Fatalf("route patch result = %+v", result)
	}
	if projected := projectRoutes(result.CandidateConfig); !projected[0].Locations[0].DownloadPacingPost {
		t.Fatal("route projection lost POST opt-in")
	}
	warnings := strings.Join(result.Diff.Warnings, " ")
	if !strings.Contains(warnings, "serving-listener") || !strings.Contains(warnings, "upstream admission") {
		t.Fatalf("scope-change preview missed the publication fence or slot guidance: %s", warnings)
	}
	var transfer bool
	for _, explanation := range result.Diff.Explanations {
		transfer = transfer || explanation.Code == "download_pacing.transfer_time"
	}
	if !transfer {
		t.Fatalf("scope-change preview missed transfer-time guidance: %+v", result.Diff.Explanations)
	}
	if _, err := applyPatch(result.CandidateConfig, patchRequest{Op: op.Op, RouteID: &id}); err == nil {
		t.Fatal("missing enabled value was accepted")
	}
	if _, err := applyPatch(result.CandidateConfig, patchRequest{Op: op.Op, RouteID: ptr("missing"), Enabled: ptr(false)}); err == nil {
		t.Fatal("unknown route ID was accepted")
	}
	if _, err := executePatchBatch(context.Background(), patchBatchBaseline{Config: cfg}, "", []patchRequest{{
		Op: op.Op, ServerIndex: ptr(0), LocationIndex: ptr(0), Enabled: ptr(true),
	}}); err == nil {
		t.Fatal("positional route target without base_version was accepted")
	}
}

func TestIssue81GlobalLifecycleProjectionComesFromRegistry(t *testing.T) {
	cfg := parseIssue81Config(t, `[global]
worker_threads = "auto"
log_level = "info"
log_format = "text"
shutdown_timeout = "30s"
reload_timeout = "10s"
redact_min_secret_length = 8
`)
	got := projectIssue81TrafficControls(cfg)
	if got.Global == nil {
		t.Fatal("global projection is nil")
	}
	paths := map[string]string{
		"worker_threads":                      "global.worker_threads",
		"log_level":                           "global.log_level",
		"log_format":                          "global.log_format",
		"shutdown_timeout":                    "global.shutdown_timeout",
		"reload_timeout":                      "global.reload_timeout",
		"redact_min_secret_length":            "global.redact_min_secret_length",
		"inspection.max_guest_capacity_bytes": "global.inspection.max_guest_capacity_bytes",
	}
	for field, path := range paths {
		entry, ok := lifecycle.Lookup(path)
		if !ok {
			t.Fatalf("registry missing %s", path)
		}
		metadata, ok := got.Global.Lifecycle[field]
		if !ok {
			t.Fatalf("projection missing lifecycle metadata for %s", field)
		}
		if metadata.Class != entry.Class.String() || metadata.Subsystem != string(entry.Subsystem) ||
			metadata.Reason != entry.Reason {
			t.Fatalf("metadata for %s is not registry-derived: %#v vs %#v", field, metadata, entry)
		}
	}
}

func TestIssue81InspectionProjectionPreservesExplicitZero(t *testing.T) {
	cfg := parseIssue81Config(t, `
[global.inspection]
mode = "observe"
max_buffered_bytes = "128m"
max_guest_capacity_bytes = "48m"
max_response_header_bytes = "32k"
max_concurrent_evaluations = 0
evaluation_queue_timeout = "0s"
body_timeout = "0s"
`)
	encoded, err := json.Marshal(projectGlobalSettings(cfg).Inspection)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"mode": "observe", "max_buffered_bytes": "128m",
		"max_guest_capacity_bytes":  "48m",
		"max_response_header_bytes": "32k", "max_concurrent_evaluations": float64(0),
		"evaluation_queue_timeout": "0s", "body_timeout": "0s",
	}
	for field, value := range want {
		if got[field] != value {
			t.Errorf("%s = %#v, want %#v", field, got[field], value)
		}
	}
	empty, err := json.Marshal(projectGlobalSettings(&config.Config{}).Inspection)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(empty, &got); err != nil {
		t.Fatal(err)
	}
	if got["body_timeout"] != nil || got["evaluation_queue_timeout"] != nil {
		t.Fatalf("absent timeouts must not become explicit zero: %s", empty)
	}
}

func TestIssue81LocationRateLimitProjectionDoesNotExposeMaxConns(t *testing.T) {
	cfg := parseIssue81Config(t, `
[[servers]]
listen = "127.0.0.1:8080"
[[servers.locations]]
root = "."
[servers.locations.match]
type = "prefix"
path = "/"
[servers.locations.rate_limit]
enabled = true
rate = 4
burst = 8
key = "ip"
`)
	encoded, err := json.Marshal(projectRoutes(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "max_conns") {
		t.Fatalf("location projection widened global-only max_conns semantics: %s", encoded)
	}
}

func TestIssue81ProjectionIsCompleteByDefaultAndJSONCompatible(t *testing.T) {
	cfg := parseIssue81Config(t, `
[[servers]]
listen = "127.0.0.1:8080"
[[servers.locations]]
root = "."
[servers.locations.match]
type = "prefix"
path = "/"
`)
	projection := projectIssue81TrafficControls(cfg)
	if projection.Global == nil || projection.Compression == nil || projection.RateLimit == nil || projection.Cache == nil {
		t.Fatalf("complete projection contains nil section: %#v", projection)
	}
	if projection.Compression.Encoders == nil || projection.Compression.Types == nil {
		t.Fatalf("empty compression arrays must encode as [] rather than null: %#v", projection.Compression)
	}
	encoded, err := json.Marshal(projection)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	cache, ok := wire["cache"].(map[string]any)
	if !ok {
		t.Fatalf("cache wire shape=%T", wire["cache"])
	}
	if cache["memory_max_size"] != cache["memory_max"] {
		t.Fatalf("compatibility alias mismatch: %v", cache)
	}
}

func TestIssue81ProjectionNeverCarriesRawSecrets(t *testing.T) {
	const marker = "ISSUE81_LITERAL_ADMIN_SECRET"
	cfg := parseIssue81Config(t, `
[admin]
enabled = true
listen = "127.0.0.1:9090"
token = "`+marker+`"

[[servers]]
listen = "127.0.0.1:8080"
[[servers.locations]]
root = "."
[servers.locations.match]
type = "prefix"
path = "/"
`)
	encoded, err := json.Marshal(projectIssue81TrafficControls(cfg))
	if err != nil {
		t.Fatal(err)
	}
	wire := string(encoded)
	if strings.Contains(wire, marker) || strings.Contains(wire, `"token"`) {
		t.Fatalf("safe projection leaked secret-bearing admin state: %s", wire)
	}
}
