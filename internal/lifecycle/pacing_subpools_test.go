// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package lifecycle

import (
	"reflect"
	"testing"

	"jul/internal/config"
)

func TestPacingSubpoolLifecycleExtractorsIncludePoolsAndBindings(t *testing.T) {
	cfg := &config.Config{
		DownloadPacing: &config.DownloadPacingConfig{
			LendUnusedCapacity: true,
			Subpools: map[string]config.PacingSubpoolConfig{
				"exports": {
					RateBytesPerSecond:         700,
					BurstBytes:                 600,
					ReservedRateBytesPerSecond: 500,
				},
			},
		},
		UploadPacing: &config.UploadPacingConfig{
			Subpools: map[string]config.PacingSubpoolConfig{
				"ingest": {RateBytesPerSecond: 300, BurstBytes: 200},
			},
		},
		Servers: []config.ServerConfig{{Listen: ":8080", Locations: []config.LocationConfig{{
			DownloadPacingSubpool: "exports",
			UploadPacingSubpool:   "ingest",
		}}}},
	}
	for path, want := range map[string]any{
		"download_pacing.lend_unused_capacity":                      true,
		"download_pacing.subpools.*.rate_bytes_per_second":          map[string]any{"exports": 700},
		"download_pacing.subpools.*.reserved_rate_bytes_per_second": map[string]any{"exports": 500},
		"upload_pacing.subpools.*.burst_bytes":                      map[string]any{"ingest": 200},
	} {
		got, ok := EffectiveValue(cfg, path)
		if !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, %t; want %#v", path, got, ok, want)
		}
	}
	for _, path := range []string{
		"servers.*.locations.*.download_pacing_subpool",
		"servers.*.locations.*.upload_pacing_subpool",
	} {
		if _, ok := EffectiveValue(cfg, path); !ok {
			t.Errorf("%s has no extractor", path)
		}
	}
}
