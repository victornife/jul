// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package observability

import (
	"strings"
	"sync/atomic"

	"jul/internal/downloadbudget"

	"github.com/prometheus/client_golang/prometheus"
)

type DownloadPacingMetricsSnapshot struct {
	Enabled               bool
	LendUnusedCapacity    bool
	RateBytesPerSecond    int64
	BurstBytes            int64
	Waiters               int
	Outstanding           int
	ReservedBytes         int64
	AvailableBytes        int64
	ChargedBytes          uint64
	Waits                 uint64
	QueueRejected         uint64
	PostAdmissionRefusals uint64
	Subpools              []downloadbudget.SubpoolSnapshot
	// UploadRefusals and UploadFailures are populated only for the upload
	// direction: pre-read refusals and paced-body 408 terminations.
	UploadRefusals uint64
	UploadFailures uint64
}

type downloadPacingCollector struct {
	source        atomic.Pointer[func() DownloadPacingMetricsSnapshot]
	enabled       *prometheus.Desc
	waiters       *prometheus.Desc
	outstanding   *prometheus.Desc
	reservedBytes *prometheus.Desc
	chargedBytes  *prometheus.Desc
	waits         *prometheus.Desc
	queueRejected *prometheus.Desc
	subpool       []*prometheus.Desc
}

type pacingPoolMetric struct {
	suffix string
	help   string
	kind   prometheus.ValueType
	value  func(downloadbudget.SubpoolSnapshot) float64
}

var pacingPoolMetrics = []pacingPoolMetric{
	{"waiters", "Current child-budget waiters.", prometheus.GaugeValue, func(p downloadbudget.SubpoolSnapshot) float64 { return float64(p.Waiters) }},
	{"grants", "Current outstanding child grants, including grants waiting on the parent.", prometheus.GaugeValue, func(p downloadbudget.SubpoolSnapshot) float64 { return float64(p.Outstanding) }},
	{"charged_bytes_total", "Body bytes charged to the child budget at settlement.", prometheus.CounterValue, func(p downloadbudget.SubpoolSnapshot) float64 { return float64(p.ChargedBytes) }},
	{"waits_total", "Acquisitions that entered the child-budget wait queue.", prometheus.CounterValue, func(p downloadbudget.SubpoolSnapshot) float64 { return float64(p.Waits) }},
	{"queue_rejections_total", "Acquisitions refused by the full child wait queue.", prometheus.CounterValue, func(p downloadbudget.SubpoolSnapshot) float64 { return float64(p.QueueRejected) }},
	{"reserved_demand_ready_events_total", "Transitions to schedulable reserved demand while another source held a parent permit.", prometheus.CounterValue, func(p downloadbudget.SubpoolSnapshot) float64 { return float64(p.ReservedDemandReadyEvents) }},
	{"last_reserved_demand_ready_timestamp_seconds", "Unix timestamp of the latest reserved-demand readiness event, or zero if none was observed.", prometheus.GaugeValue, func(p downloadbudget.SubpoolSnapshot) float64 {
		if p.LastReservedDemandReady.IsZero() {
			return 0
		}
		return float64(p.LastReservedDemandReady.UnixNano()) / 1e9
	}},
}

func newDownloadPacingCollector() *downloadPacingCollector {
	return newPacingCollector("download", "responses")
}

// newPacingCollector builds the budget gauges for one direction. Upload and
// download budgets are independent, so their series never share names.
func newPacingCollector(direction, subjects string) *downloadPacingCollector {
	name := func(suffix string) string { return "jul_" + direction + "_pacing_" + suffix }
	title := strings.ToUpper(direction[:1]) + direction[1:]
	c := &downloadPacingCollector{
		enabled:       prometheus.NewDesc(name("enabled"), "Whether new eligible "+subjects+" use the process "+direction+" budget.", nil, nil),
		waiters:       prometheus.NewDesc(name("waiters"), "Current requests waiting at the "+direction+" parent arbiter or byte budget.", nil, nil),
		outstanding:   prometheus.NewDesc(name("grants"), "Current outstanding "+direction+" budget grants.", nil, nil),
		reservedBytes: prometheus.NewDesc(name("reserved_bytes"), "Body bytes reserved by "+direction+" budget grants and waiters.", nil, nil),
		chargedBytes:  prometheus.NewDesc(name("charged_bytes_total"), "Body bytes charged to the "+direction+" budget at grant settlement.", nil, nil),
		waits:         prometheus.NewDesc(name("waits_total"), title+" acquisitions that waited at either parent stage, counted once.", nil, nil),
		queueRejected: prometheus.NewDesc(name("queue_rejections_total"), title+" budget acquisitions refused because the wait queue was full.", nil, nil),
	}
	for _, metric := range pacingPoolMetrics {
		c.subpool = append(c.subpool, prometheus.NewDesc(name("subpool_"+metric.suffix), metric.help, []string{"pool"}, nil))
	}
	return c
}

func (c *downloadPacingCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, desc := range []*prometheus.Desc{c.enabled, c.waiters, c.outstanding, c.reservedBytes, c.chargedBytes, c.waits, c.queueRejected} {
		ch <- desc
	}
	for _, desc := range c.subpool {
		ch <- desc
	}
}

func (c *downloadPacingCollector) Collect(ch chan<- prometheus.Metric) {
	var s DownloadPacingMetricsSnapshot
	if source := c.source.Load(); source != nil && *source != nil {
		s = (*source)()
	}
	enabled := 0.0
	if s.Enabled {
		enabled = 1
	}
	ch <- prometheus.MustNewConstMetric(c.enabled, prometheus.GaugeValue, enabled)
	ch <- prometheus.MustNewConstMetric(c.waiters, prometheus.GaugeValue, float64(s.Waiters))
	ch <- prometheus.MustNewConstMetric(c.outstanding, prometheus.GaugeValue, float64(s.Outstanding))
	ch <- prometheus.MustNewConstMetric(c.reservedBytes, prometheus.GaugeValue, float64(s.ReservedBytes))
	ch <- prometheus.MustNewConstMetric(c.chargedBytes, prometheus.CounterValue, float64(s.ChargedBytes))
	ch <- prometheus.MustNewConstMetric(c.waits, prometheus.CounterValue, float64(s.Waits))
	ch <- prometheus.MustNewConstMetric(c.queueRejected, prometheus.CounterValue, float64(s.QueueRejected))
	for _, pool := range s.Subpools {
		for i, metric := range pacingPoolMetrics {
			ch <- prometheus.MustNewConstMetric(c.subpool[i], metric.kind, metric.value(pool), pool.Name)
		}
	}
}

func (m *Metrics) SetDownloadPacingSource(source func() DownloadPacingMetricsSnapshot) {
	m.downloadPacing.source.Store(&source)
}

// ObserveDownloadPacingSelection records a bounded serving-path decision.
func (m *Metrics) ObserveDownloadPacingSelection(outcome string) {
	switch outcome {
	case "selected", "bypassed_scope", "bypassed_head", "bypassed_other",
		"rejected_request", "rejected_route", "rejected_deadline", "rejected_budget", "rejected_transition":
	default:
		outcome = "unknown"
	}
	m.downloadSelections.WithLabelValues(outcome).Inc()
}

// ObserveDownloadPostAdmissionRefusal records a bounded pre-dispatch refusal.
func (m *Metrics) ObserveDownloadPostAdmissionRefusal(reason string) {
	switch reason {
	case "timeout", "queue_full", "unavailable":
	default:
		reason = "unknown"
	}
	m.downloadPostAdmission.WithLabelValues(reason).Inc()
	m.downloadPostRefusals.Add(1)
}

// ObserveDownloadPacingFailure records a bounded paced response termination.
func (m *Metrics) ObserveDownloadPacingFailure(reason, phase string) {
	switch reason {
	case "canceled", "wait_timeout", "write_timeout", "stream_failure":
	default:
		reason = "unknown"
	}
	switch phase {
	case "pre_commit", "committed":
	default:
		phase = "unknown"
	}
	m.downloadFailures.WithLabelValues(reason, phase).Inc()
}

// DownloadPostAdmissionRefusalCount returns the process-lifetime total.
func (m *Metrics) DownloadPostAdmissionRefusalCount() uint64 {
	return m.downloadPostRefusals.Load()
}

// SetUploadPacingSource installs the upload budget snapshot source.
func (m *Metrics) SetUploadPacingSource(source func() DownloadPacingMetricsSnapshot) {
	m.uploadPacing.source.Store(&source)
}

// ObserveUploadPacingSelection records a bounded upload serving-path decision.
func (m *Metrics) ObserveUploadPacingSelection(outcome string) {
	switch outcome {
	case "selected", "disabled", "rejected_request", "rejected_deadline", "rejected_unavailable", "rejected_transition":
	default:
		outcome = "unknown"
	}
	m.uploadSelections.WithLabelValues(outcome).Inc()
}

// ObserveUploadPacingRefusal records a bounded pre-dispatch upload refusal.
func (m *Metrics) ObserveUploadPacingRefusal(reason string) {
	switch reason {
	case "admission_timeout", "admission_queue_full", "admission_unavailable",
		"transition", "unavailable", "unsupported_request", "unsupported_deadline", "unsupported_method":
	default:
		reason = "unknown"
	}
	m.uploadRefusals.WithLabelValues(reason).Inc()
	m.uploadRefusalCount.Add(1)
}

// ObserveUploadPacingFailure records a bounded paced request-body termination.
func (m *Metrics) ObserveUploadPacingFailure(reason string) {
	switch reason {
	case "read_stall_timeout", "max_duration", "read_timeout":
	default:
		reason = "unknown"
	}
	m.uploadFailures.WithLabelValues(reason).Inc()
	m.uploadFailureCount.Add(1)
}

// UploadPacingRefusalCount returns process-lifetime upload refusals.
func (m *Metrics) UploadPacingRefusalCount() uint64 { return m.uploadRefusalCount.Load() }

// UploadPacingFailureCount returns process-lifetime paced upload failures.
func (m *Metrics) UploadPacingFailureCount() uint64 { return m.uploadFailureCount.Load() }
