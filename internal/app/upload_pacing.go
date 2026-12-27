// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"net/http"
	"time"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/middleware"
	"jul/internal/observability"
)

func selectUploadPacingBudget(manager *downloadbudget.SubpoolManager, loc config.LocationConfig) (downloadbudget.PacingBudget, error) {
	if manager == nil {
		return nil, downloadbudget.ErrClosed
	}
	if loc.UploadPacingSubpool == "" {
		return manager.SelectGlobal()
	}
	return manager.Select(loc.UploadPacingSubpool)
}

// uploadPacingMiddleware returns the route's request-body pacing layer. A
// route that is not opted in only releases the boundary's unpaced lease, so
// enabling upload pacing never waits for bodies outside its scope. It wraps
// WAF inspection, which admits after its header phase and then reads the paced
// body; routes without inspection admit inside the proxy, after upstream
// admission.
func uploadPacingMiddleware(c *config.Config, srv config.ServerConfig, loc config.LocationConfig, subpools *downloadbudget.SubpoolManager, metrics *observability.Metrics, wrapBudget func(*http.Request, downloadbudget.PacingBudget) downloadbudget.PacingBudget) middleware.Middleware {
	if len(loc.UploadPacingMethods) == 0 {
		opts := middleware.UploadPacingOptions{DeferScopedRefusal: true}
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
		Methods:            methods,
		AdmissionTimeout:   c.UploadPacing.RouteAdmissionTimeout(loc),
		ReadStallTimeout:   c.UploadPacing.RouteReadStallTimeout(loc),
		MaxUploadDuration:  c.UploadPacing.RouteMaxUploadDuration(loc),
		TrackPoolBinding:   subpools != nil,
		GlobalPool:         loc.UploadPacingSubpool == "",
		DeferScopedRefusal: true,
		// The listener's effective read_timeout, shared by every virtual host
		// and protocol on the address, not the matched block's own value.
		ListenerReadTimeout: listenerReadTimeout(c, srv.Listen),
	}
	if c.UploadPacing != nil && c.UploadPacing.Enabled {
		opts.RoutePool = loc.UploadPacingSubpool
	}
	if metrics != nil {
		opts.OnSelection = metrics.ObserveUploadPacingSelection
		opts.OnRefusal = metrics.ObserveUploadPacingRefusal
		opts.OnFailure = metrics.ObserveUploadPacingFailure
	}
	pacing := middleware.UploadPacing(opts)
	return func(next http.Handler) http.Handler {
		handler := pacing(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			selection, selected := downloadbudget.UploadSelectionFromContext(r.Context())
			pacedBody := methods[r.Method] && r.Body != nil && r.Body != http.NoBody && r.ContentLength != 0
			if selected && pacedBody && c.UploadPacing != nil && c.UploadPacing.Enabled &&
				selection.Pacer == nil && selection.Err == nil {
				if subpools == nil {
					if selection.Budget == nil {
						selection.Err = downloadbudget.ErrClosed
					}
				} else {
					var pool downloadbudget.PacingBudget
					var err error
					if loc.UploadPacingSubpool != "" {
						pool, err = subpools.SelectFromBindings(loc.UploadPacingSubpool, downloadbudget.GenerationPoolBindingsFrom(r.Context()).Upload)
						if err == downloadbudget.ErrTransition {
							err = downloadbudget.ErrScopedTransition
						}
					} else {
						pool, err = selectUploadPacingBudget(subpools, loc)
					}
					if err != nil {
						selection.Err = err
					} else {
						if wrapBudget != nil {
							pool = wrapBudget(r, pool)
						}
						selection.Pacer = pool
					}
				}
				r = r.WithContext(downloadbudget.WithUploadSelection(r.Context(), selection))
			}
			handler.ServeHTTP(w, r)
		})
	}
}

func listenerReadTimeout(c *config.Config, listen string) time.Duration {
	if srv := config.ListenerServer(c.Servers, listen); srv != nil {
		return srv.ReadTimeout.Std()
	}
	return 0
}

func uploadPacingSnapshot(manager *downloadbudget.SubpoolManager, metrics *observability.Metrics) func() observability.DownloadPacingMetricsSnapshot {
	return func() observability.DownloadPacingMetricsSnapshot {
		runtime := manager.RuntimeSnapshot()
		snapshot := runtime.Parent
		return observability.DownloadPacingMetricsSnapshot{
			Enabled: runtime.Enabled, RateBytesPerSecond: snapshot.Policy.Rate, BurstBytes: snapshot.Policy.Burst,
			LendUnusedCapacity: runtime.LendUnused,
			Waiters:            snapshot.Waiters, Outstanding: snapshot.Outstanding,
			ReservedBytes: snapshot.ReservedBytes, ChargedBytes: snapshot.ChargedBytes,
			Waits: snapshot.Waits, QueueRejected: snapshot.QueueRejected, AvailableBytes: snapshot.AvailableBytes,
			UploadRefusals: metrics.UploadPacingRefusalCount(), UploadFailures: metrics.UploadPacingFailureCount(),
			Subpools: runtime.Subpools,
		}
	}
}
