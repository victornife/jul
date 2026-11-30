// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"math"
	"testing"
	"time"
)

func TestReceiverWindowExcess(t *testing.T) {
	start := time.Unix(0, 0)
	for _, tc := range []struct {
		name    string
		rate    int64
		samples []sample
		want    float64
	}{
		{"overlap", 100, []sample{{start, 100}, {start.Add(100 * time.Millisecond), 100}}, 190},
		{"large-rate", 1 << 30, []sample{{start, 200}, {start.Add(20 * time.Second), 500}}, 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := collector{samples: tc.samples}
			if got := c.excess(tc.rate); math.Abs(got-tc.want) > 0.001 {
				t.Fatalf("maximum excess = %v, want %v", got, tc.want)
			}
		})
	}
}
