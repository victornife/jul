// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/middleware"
	"jul/internal/observability"
)

// uploadPacingMiddleware returns the route's request-body pacing layer. A
// route that is not opted in only releases the boundary's unpaced lease, so
// enabling upload pacing never waits for bodies outside its scope. It wraps
// WAF inspection, which then reads the paced body; routes without inspection
// admit inside the proxy, after upstream admission.
func uploadPacingMiddleware(c *config.Config, srv config.ServerConfig, loc config.LocationConfig, inspectsBody bool, metrics *observability.Metrics) middleware.Middleware {
	if len(loc.UploadPacingMethods) == 0 {
		return middleware.ReleaseUploadLease
	}
	methods := make(map[string]bool, len(loc.UploadPacingMethods))
	for _, method := range loc.UploadPacingMethods {
		methods[method] = true
	}
	opts := middleware.UploadPacingOptions{
		Methods:           methods,
		AdmissionTimeout:  c.UploadPacing.EffectiveAdmissionTimeout(),
		ReadStallTimeout:  c.UploadPacing.EffectiveReadStallTimeout(),
		MaxUploadDuration: c.UploadPacing.EffectiveMaxUploadDuration(),
		HTTP3ReadTimeout:  srv.ReadTimeout.Std(),
		AdmitInMiddleware: inspectsBody,
	}
	if metrics != nil {
		opts.OnSelection = metrics.ObserveUploadPacingSelection
		opts.OnRefusal = metrics.ObserveUploadPacingRefusal
		opts.OnFailure = metrics.ObserveUploadPacingFailure
	}
	return middleware.UploadPacing(opts)
}

func uploadPacingSnapshot(manager *downloadbudget.Manager, metrics *observability.Metrics) func() observability.DownloadPacingMetricsSnapshot {
	return func() observability.DownloadPacingMetricsSnapshot {
		snapshot, enabled := manager.Snapshot()
		return observability.DownloadPacingMetricsSnapshot{
			Enabled: enabled, RateBytesPerSecond: snapshot.Policy.Rate, BurstBytes: snapshot.Policy.Burst,
			Waiters: snapshot.Waiters, Outstanding: snapshot.Outstanding,
			ReservedBytes: snapshot.ReservedBytes, ChargedBytes: snapshot.ChargedBytes,
			Waits: snapshot.Waits, QueueRejected: snapshot.QueueRejected, AvailableBytes: snapshot.AvailableBytes,
			UploadRefusals: metrics.UploadPacingRefusalCount(), UploadFailures: metrics.UploadPacingFailureCount(),
		}
	}
}
