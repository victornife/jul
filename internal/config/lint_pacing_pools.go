// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"fmt"
	"math"
)

// PacingSubpoolDiagnostics reports non-blocking rate and burst oversubscription.
func PacingSubpoolDiagnostics(c *Config) []Diagnostic {
	var diags []Diagnostic
	if c.DownloadPacing != nil {
		diags = append(diags, pacingSubpoolOversubscription(
			"download_pacing", c.DownloadPacing.RateBytesPerSecond, c.DownloadPacing.BurstBytes,
			c.DownloadPacing.Subpools,
		)...)
	}
	if c.UploadPacing != nil {
		diags = append(diags, pacingSubpoolOversubscription(
			"upload_pacing", c.UploadPacing.RateBytesPerSecond, c.UploadPacing.BurstBytes,
			c.UploadPacing.Subpools,
		)...)
	}
	return diags
}

func pacingSubpoolOversubscription(direction string, parentRate, parentBurst int64, pools map[string]PacingSubpoolConfig) []Diagnostic {
	if len(pools) == 0 {
		return nil
	}
	var totalRate, totalBurst int64
	for _, pool := range pools {
		totalRate = checkedPacingTotal(totalRate, pool.RateBytesPerSecond)
		totalBurst = checkedPacingTotal(totalBurst, pool.BurstBytes)
	}

	var diags []Diagnostic
	if totalRate > parentRate {
		diags = append(diags, Diagnostic{
			Code:     "pacing.subpool_rates_oversubscribed",
			Severity: SeverityWarning,
			Field:    direction + ".subpools",
			Message:  fmt.Sprintf("configured sub-pool maximum rates total %d bytes/s, above the parent rate of %d bytes/s; simultaneously active pools and direct-global traffic compete for parent capacity", totalRate, parentRate),
			Hint:     "lower child maximum rates or raise the parent rate; child maxima are hard ceilings, not minimum shares",
		})
	}
	if totalBurst > parentBurst {
		diags = append(diags, Diagnostic{
			Code:     "pacing.subpool_bursts_oversubscribed",
			Severity: SeverityWarning,
			Field:    direction + ".subpools",
			Message:  fmt.Sprintf("configured sub-pool bursts total %d bytes, above the parent burst of %d bytes; simultaneous bursts compete for parent credit", totalBurst, parentBurst),
			Hint:     "lower child burst sizes or raise the parent burst; each transfer still needs matching child and parent credit",
		})
	}
	return diags
}

func checkedPacingTotal(total, value int64) int64 {
	if value > math.MaxInt64-total {
		return math.MaxInt64
	}
	return total + value
}
