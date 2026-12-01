// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package observability

import (
	"sync/atomic"

	"github.com/prometheus/client_golang/prometheus"
)

type DownloadPacingMetricsSnapshot struct {
	Enabled               bool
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
}

func newDownloadPacingCollector() *downloadPacingCollector {
	return &downloadPacingCollector{
		enabled:       prometheus.NewDesc("jul_download_pacing_enabled", "Whether new eligible responses use the process download budget.", nil, nil),
		waiters:       prometheus.NewDesc("jul_download_pacing_waiters", "Current requests waiting for download budget grants.", nil, nil),
		outstanding:   prometheus.NewDesc("jul_download_pacing_grants", "Current outstanding download budget grants.", nil, nil),
		reservedBytes: prometheus.NewDesc("jul_download_pacing_reserved_bytes", "Body bytes reserved by download budget grants and waiters.", nil, nil),
		chargedBytes:  prometheus.NewDesc("jul_download_pacing_charged_bytes_total", "Body bytes charged to the download budget at grant settlement.", nil, nil),
		waits:         prometheus.NewDesc("jul_download_pacing_waits_total", "Download budget acquisitions that entered the bounded wait queue.", nil, nil),
		queueRejected: prometheus.NewDesc("jul_download_pacing_queue_rejections_total", "Download budget acquisitions refused because the wait queue was full.", nil, nil),
	}
}

func (c *downloadPacingCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, desc := range []*prometheus.Desc{c.enabled, c.waiters, c.outstanding, c.reservedBytes, c.chargedBytes, c.waits, c.queueRejected} {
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
