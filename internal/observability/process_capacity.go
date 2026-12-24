// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package observability

import (
	"math"
	"runtime"
	"time"
)

const DescriptorNearLimit = 0.8

// ProcessCapacity samples the existing process collector, without scraping
// request series or advancing the Overview's CPU or request-rate baseline.
type ProcessCapacity struct {
	SampledAt      time.Time
	RSSBytes       *uint64
	Descriptors    *uint64
	Limit          *uint64
	DescriptorKind string
}

func (m *Metrics) ProcessCapacity() ProcessCapacity {
	out := ProcessCapacity{SampledAt: time.Now(), DescriptorKind: "file_descriptors"}
	if runtime.GOOS == "windows" {
		out.DescriptorKind = "handles"
	}
	// Failed or unsupported measurements are omitted by this collector.
	families, err := m.processRegistry.Gather()
	if err != nil {
		return out
	}
	for _, f := range families {
		v := lastGauge(f)
		if v < 0 || v >= 1<<53 || math.IsNaN(v) {
			continue
		}
		switch f.GetName() {
		case "process_resident_memory_bytes":
			out.RSSBytes = new(uint64(v))
		case "process_open_fds":
			out.Descriptors = new(uint64(v))
		case "process_max_fds":
			// Prometheus reports a synthetic Windows-wide maximum, not an
			// installed process limit.
			if v > 0 && (runtime.GOOS == "linux" || runtime.GOOS == "darwin") {
				out.Limit = new(uint64(v))
			}
		}
	}
	return out
}
