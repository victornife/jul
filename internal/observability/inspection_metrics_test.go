// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package observability

import (
	"strings"
	"testing"

	"jul/internal/inspection"
)

func TestDownloadPacingMetricsReportBoundedSnapshot(t *testing.T) {
	m := NewMetrics()
	m.ObserveDownloadPacingSelection("selected")
	m.ObserveDownloadPacingSelection("untrusted-route-1")
	m.ObserveDownloadPacingSelection("untrusted-route-2")
	m.SetDownloadPacingSource(func() DownloadPacingMetricsSnapshot {
		return DownloadPacingMetricsSnapshot{Enabled: true, Waiters: 2, Outstanding: 3, ReservedBytes: 40, Waits: 5, QueueRejected: 6}
	})
	families, err := m.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{
		"jul_download_pacing_enabled": 1, "jul_download_pacing_waiters": 2,
		"jul_download_pacing_grants": 3, "jul_download_pacing_reserved_bytes": 40,
		"jul_download_pacing_waits_total": 5, "jul_download_pacing_queue_rejections_total": 6,
	}
	for _, family := range families {
		if family.GetName() == "jul_download_pacing_selections_total" {
			series := family.GetMetric()
			if len(series) != 2 {
				t.Fatalf("unbounded selection series: %v", series)
			}
			for _, metric := range series {
				outcome := metric.GetLabel()[0].GetValue()
				if outcome == "unknown" && metric.GetCounter().GetValue() != 2 ||
					outcome == "selected" && metric.GetCounter().GetValue() != 1 ||
					outcome != "unknown" && outcome != "selected" {
					t.Fatalf("unexpected selection series: %v", metric)
				}
			}
			continue
		}
		if !strings.HasPrefix(family.GetName(), "jul_download_pacing_") {
			continue
		}
		expected, ok := want[family.GetName()]
		if !ok || len(family.GetMetric()) != 1 || len(family.GetMetric()[0].GetLabel()) != 0 {
			t.Fatalf("unexpected pacing series: %v", family)
		}
		metric := family.GetMetric()[0]
		value := metric.GetGauge().GetValue()
		if metric.GetCounter() != nil {
			value = metric.GetCounter().GetValue()
		}
		if value != expected {
			t.Errorf("%s = %v, want %v", family.GetName(), value, expected)
		}
		delete(want, family.GetName())
	}
	if len(want) != 0 {
		t.Fatalf("missing pacing metrics: %v", want)
	}
}

func TestGuestReservationMetricsReportManagedCapacity(t *testing.T) {
	m := NewMetrics()
	m.SetInspectionSource(func() InspectionMetricsSnapshot {
		s := InspectionMetricsSnapshot{
			GuestCapacityBytes: 128 << 10,
			GuestCapacityLimit: 256 << 10,
		}
		s.GuestInstances[inspection.GuestFailedRetained] = 2
		return s
	})
	families, err := m.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	foundCapacity, foundLimit, foundRetained := false, false, false
	for _, family := range families {
		switch family.GetName() {
		case "jul_inspection_guest_capacity_bytes":
			if got := family.GetMetric()[0].GetGauge().GetValue(); got != 128<<10 {
				t.Errorf("reserved capacity = %v, want %d", got, 128<<10)
			}
			foundCapacity = true
		case "jul_inspection_guest_capacity_bytes_limit":
			if got := family.GetMetric()[0].GetGauge().GetValue(); got != 256<<10 {
				t.Errorf("capacity limit = %v, want %d", got, 256<<10)
			}
			foundLimit = true
		case "jul_inspection_guest_instances":
			for _, metric := range family.GetMetric() {
				for _, label := range metric.GetLabel() {
					if label.GetName() == "state" {
						if label.GetValue() == "failed_retained" {
							foundRetained = true
							if got := metric.GetGauge().GetValue(); got != 2 {
								t.Errorf("retained instance gauge = %v, want 2", got)
							}
						}
						if label.GetValue() == "teardown_unconfirmed" {
							t.Error("removed teardown-unconfirmed state is still exposed")
						}
					}
				}
			}
		}
	}
	if !foundCapacity || !foundLimit || !foundRetained {
		t.Fatalf("reservation metric families missing: capacity=%t limit=%t retained=%t", foundCapacity, foundLimit, foundRetained)
	}
}
