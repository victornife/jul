// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package observability

import (
	"fmt"
	"strings"
	"testing"

	"jul/internal/downloadbudget"
	"jul/internal/inspection"
)

func TestDownloadPacingMetricsReportBoundedSnapshot(t *testing.T) {
	m := NewMetrics()
	m.ObserveDownloadPacingSelection("selected")
	m.ObserveDownloadPacingSelection("untrusted-route-1")
	m.ObserveDownloadPacingSelection("untrusted-route-2")
	m.SetDownloadPacingSource(func() DownloadPacingMetricsSnapshot {
		return DownloadPacingMetricsSnapshot{Enabled: true, Waiters: 2, Outstanding: 3, ReservedBytes: 40, ChargedBytes: 7, Waits: 5, QueueRejected: 6}
	})
	families, err := m.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{
		"jul_download_pacing_enabled": 1, "jul_download_pacing_waiters": 2,
		"jul_download_pacing_grants": 3, "jul_download_pacing_reserved_bytes": 40,
		"jul_download_pacing_charged_bytes_total": 7,
		"jul_download_pacing_waits_total":         5, "jul_download_pacing_queue_rejections_total": 6,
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

func TestPacingPoolMetricsDropRetiredLabelsOnRename(t *testing.T) {
	m := NewMetrics()
	policy := downloadbudget.Policy{Rate: 100, Burst: 100}
	pools, err := downloadbudget.NewSubpoolManager(policy, 8, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer pools.Close()
	m.SetUploadPacingSource(func() DownloadPacingMetricsSnapshot {
		return DownloadPacingMetricsSnapshot{Subpools: pools.LiveSubpoolSnapshots()}
	})
	for i := range 40 {
		name := fmt.Sprintf("pool-%d", i)
		if err := pools.ConfigureWithLending(policy, []downloadbudget.SubpoolPolicy{{
			Name: name, Policy: policy, ReservedRateBytesPerSecond: 100,
		}}, true); err != nil {
			t.Fatal(err)
		}
		families, err := m.registry.Gather()
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, family := range families {
			if family.GetName() == "jul_upload_pacing_subpool_reserved_demand_ready_events_total" {
				found = true
			}
			if !strings.HasPrefix(family.GetName(), "jul_upload_pacing_subpool_") {
				continue
			}
			series := family.GetMetric()
			if len(series) != 1 || len(series[0].GetLabel()) != 1 ||
				series[0].GetLabel()[0].GetName() != "pool" || series[0].GetLabel()[0].GetValue() != name {
				t.Fatalf("unexpected series after rename to %q: %v", name, series)
			}
		}
		if !found {
			t.Fatal("missing per-pool reclaim counter")
		}
	}
}

func TestDownloadPacingPostAdmissionRefusalLabelsAreBounded(t *testing.T) {
	m := NewMetrics()
	m.ObserveDownloadPostAdmissionRefusal("queue_full")
	m.ObserveDownloadPostAdmissionRefusal("route-1")
	m.ObserveDownloadPostAdmissionRefusal("route-2")
	if got := m.DownloadPostAdmissionRefusalCount(); got != 3 {
		t.Fatalf("refusal count = %d, want 3", got)
	}
	families, err := m.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() != "jul_download_pacing_post_admission_refusals_total" {
			continue
		}
		got := make(map[string]float64)
		for _, metric := range family.GetMetric() {
			got[metric.GetLabel()[0].GetValue()] = metric.GetCounter().GetValue()
		}
		if len(got) != 2 || got["queue_full"] != 1 || got["unknown"] != 2 {
			t.Fatalf("unexpected refusal series: %v", got)
		}
		return
	}
	t.Fatal("POST admission refusal metric missing")
}

func TestDownloadPacingFailureLabelsAreBounded(t *testing.T) {
	m := NewMetrics()
	m.ObserveDownloadPacingFailure("wait_timeout", "committed")
	m.ObserveDownloadPacingFailure("route-1", "client-1")
	m.ObserveDownloadPacingFailure("route-2", "client-2")
	families, err := m.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() != "jul_download_pacing_failures_total" {
			continue
		}
		got := make(map[string]float64)
		for _, metric := range family.GetMetric() {
			labels := make(map[string]string)
			for _, label := range metric.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}
			got[labels["reason"]+":"+labels["phase"]] = metric.GetCounter().GetValue()
		}
		if len(got) != 2 || got["wait_timeout:committed"] != 1 || got["unknown:unknown"] != 2 {
			t.Fatalf("unexpected failure series: %v", got)
		}
		return
	}
	t.Fatal("download pacing failure metric missing")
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
