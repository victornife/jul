// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import "testing"

func TestLintPacingSubpoolOversubscription(t *testing.T) {
	pools := map[string]PacingSubpoolConfig{
		"exports": {RateBytesPerSecond: 70, BurstBytes: 40},
		"media":   {RateBytesPerSecond: 70, BurstBytes: 40},
	}

	rateOnly := pacingSubpoolOversubscription("download_pacing", 100, 100, pools)
	if len(rateOnly) != 1 || rateOnly[0].Code != "pacing.subpool_rates_oversubscribed" ||
		rateOnly[0].Severity != SeverityWarning || rateOnly[0].Hint == "" {
		t.Fatalf("rate oversubscription diagnostics = %+v", rateOnly)
	}

	burstOnly := pacingSubpoolOversubscription("upload_pacing", 200, 60, pools)
	if len(burstOnly) != 1 || burstOnly[0].Code != "pacing.subpool_bursts_oversubscribed" ||
		burstOnly[0].Severity != SeverityWarning || burstOnly[0].Hint == "" {
		t.Fatalf("burst oversubscription diagnostics = %+v", burstOnly)
	}

	if got := pacingSubpoolOversubscription("download_pacing", 140, 80, pools); len(got) != 0 {
		t.Fatalf("totals at parent limits produced diagnostics: %+v", got)
	}
}

func TestLintPacingSubpoolTotalsUseCheckedAddition(t *testing.T) {
	got := checkedPacingTotal(int64(^uint64(0)>>1)-1, 10)
	if got != int64(^uint64(0)>>1) {
		t.Fatalf("overflowed total = %d, want MaxInt64", got)
	}
}
