// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package observability

import (
	"runtime"
	"testing"
	"time"
)

func TestProcessCapacityReadsNativeCollector(t *testing.T) {
	m := NewMetrics()
	now := time.Now()
	s := m.ProcessCapacity()
	if s.SampledAt.Before(now) || s.SampledAt.After(time.Now()) {
		t.Fatalf("sample time is outside the read: %v", s.SampledAt)
	}
	switch runtime.GOOS {
	case "linux":
		if s.RSSBytes == nil || *s.RSSBytes == 0 || s.DescriptorKind != "file_descriptors" ||
			s.Descriptors == nil || *s.Descriptors == 0 || s.Limit == nil || *s.Limit == 0 {
			t.Fatalf("missing local capacity: %+v", s)
		}
	case "windows":
		if s.DescriptorKind != "handles" || s.Limit != nil {
			t.Fatalf("Windows has no usable per-process handle denominator: %+v", s)
		}
	}
}
