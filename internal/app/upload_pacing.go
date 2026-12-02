// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"time"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/middleware"
	"jul/internal/observability"
)

// uploadPacingMiddleware returns the route's request-body pacing layer. A
// route that is not opted in only releases the boundary's unpaced lease, so
// enabling upload pacing never waits for bodies outside its scope. It wraps
// WAF inspection, which admits after its header phase and then reads the paced
// body; routes without inspection admit inside the proxy, after upstream
// admission.
func uploadPacingMiddleware(c *config.Config, srv config.ServerConfig, loc config.LocationConfig, metrics *observability.Metrics) middleware.Middleware {
	if len(loc.UploadPacingMethods) == 0 {
		var opts middleware.UploadPacingOptions
		if metrics != nil {
			opts.OnSelection = metrics.ObserveUploadPacingSelection
			opts.OnRefusal = metrics.ObserveUploadPacingRefusal
		}
		return middleware.UnpacedUploadRoute(opts)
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
		// The listener's effective read_timeout, shared by every virtual host
		// and protocol on the address, not the matched block's own value.
		ListenerReadTimeout: listenerReadTimeout(c, srv.Listen),
	}
	if metrics != nil {
		opts.OnSelection = metrics.ObserveUploadPacingSelection
		opts.OnRefusal = metrics.ObserveUploadPacingRefusal
		opts.OnFailure = metrics.ObserveUploadPacingFailure
	}
	return middleware.UploadPacing(opts)
}

func listenerReadTimeout(c *config.Config, listen string) time.Duration {
	if srv := config.ListenerServer(c.Servers, listen); srv != nil {
		return srv.ReadTimeout.Std()
	}
	return 0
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
