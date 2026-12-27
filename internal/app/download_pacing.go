// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/middleware"
	"jul/internal/observability"
	"jul/internal/router"
	"jul/internal/websocketx"
)

func selectDownloadPacingBudget(manager *downloadbudget.SubpoolManager, loc config.LocationConfig) (downloadbudget.PacingBudget, error) {
	if manager == nil {
		return nil, downloadbudget.ErrClosed
	}
	if loc.DownloadPacingSubpool == "" {
		return manager.SelectGlobal()
	}
	return manager.Select(loc.DownloadPacingSubpool)
}

func validateDownloadPacingRoute(cfg *config.Config, i, j int, action string) error {
	server, loc := cfg.Servers[i], cfg.Servers[i].Locations[j]
	eligible := !loc.GRPC && (action == router.ActionStatic || action == router.ActionProxy)
	if loc.DownloadPacingPost && !eligible {
		return fmt.Errorf("download pacing route %d/%d: POST pacing requires a static or non-gRPC proxy route", i, j)
	}
	enabled := cfg.DownloadPacing != nil && cfg.DownloadPacing.Enabled
	if (enabled || loc.DownloadPacingPost) && eligible &&
		(len(server.Plugins) > 0 || len(loc.Plugins) > 0 || loc.Plugin != "") {
		return fmt.Errorf("download pacing route %d/%d: plugins are not supported on eligible static or proxy routes", i, j)
	}
	return nil
}

func validateDownloadPacingRoutes(cfg *config.Config) error {
	for i, server := range cfg.Servers {
		for j, loc := range server.Locations {
			if (cfg.DownloadPacing == nil || !cfg.DownloadPacing.Enabled) && !loc.DownloadPacingPost {
				continue
			}
			action, err := router.ActionOf(loc)
			if err != nil {
				return fmt.Errorf("download pacing route %d/%d: %w", i, j, err)
			}
			if err := validateDownloadPacingRoute(cfg, i, j, action); err != nil {
				return err
			}
		}
	}
	return nil
}

func downloadPacingFence(manager *downloadbudget.Manager, metrics *observability.Metrics, log *slog.Logger) middleware.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			selection, ok := downloadbudget.SelectionFromContext(r.Context())
			if !ok {
				selection.Budget, selection.Lease, selection.Err = manager.SelectTracked()
			}
			budget, unpaced, err := selection.Budget, selection.Lease, selection.Err
			if err != nil && !errors.Is(err, downloadbudget.ErrScopedTransition) {
				refuseDownloadPacingSelection(w, r, metrics, log, err)
				return
			}
			if unpaced != nil {
				defer unpaced.Done()
			}
			if !ok && budget != nil {
				r = r.WithContext(downloadbudget.WithSelection(r.Context(), selection))
			}
			next.ServeHTTP(w, r)
		})
	}
}

func refuseDownloadPacingSelection(w http.ResponseWriter, r *http.Request, metrics *observability.Metrics, log *slog.Logger, err error) int {
	if cleanupErr := middleware.BoundPacingRefusalCleanup(w, r); cleanupErr != nil {
		middleware.SetPacingReason(r.Context(), "download_unsupported_deadline")
		if log != nil {
			log.Error("download pacing could not bound transition cleanup", "error", cleanupErr)
		}
		panic(http.ErrAbortHandler)
	}
	if verifier := middleware.ClientCertVerifierFrom(r.Context()); verifier != nil {
		if _, err := verifier(r.TLS, false); err != nil {
			http.Error(w, "client certificate required", http.StatusForbidden)
			return http.StatusForbidden
		}
	}
	message, reason, outcome := "download pacing unavailable", "download_unavailable", "rejected_budget"
	if errors.Is(err, downloadbudget.ErrTransition) {
		message, reason, outcome = "download pacing transition unavailable", "download_transition", "rejected_transition"
	}
	if metrics != nil {
		metrics.ObserveDownloadPacingSelection(outcome)
	}
	middleware.SetPacingReason(r.Context(), reason)
	if !errors.Is(err, downloadbudget.ErrClosed) {
		w.Header().Set("Retry-After", "1")
	}
	http.Error(w, message, http.StatusServiceUnavailable)
	return http.StatusServiceUnavailable
}

func downloadPacingHandler(rtr *router.Router, addr string, cfg *config.Config, subpools *downloadbudget.SubpoolManager, compression middleware.Middleware, log *slog.Logger, metrics *observability.Metrics, wrapBudget func(*http.Request, downloadbudget.PacingBudget) downloadbudget.PacingBudget) (http.Handler, error) {
	eligibleRoutes := make(map[[2]int]bool)
	postRoutes := make(map[[2]int]bool)
	proxyRoutes := make(map[[2]int]bool)
	namedRoutes := make(map[[2]int]*namedPacingPolicy)
	for i, server := range cfg.Servers {
		for j, loc := range server.Locations {
			action, err := router.ActionOf(loc)
			if err != nil {
				return nil, fmt.Errorf("download pacing route %d/%d: %w", i, j, err)
			}
			eligibleRoutes[[2]int{i, j}] = router.DownloadPacingEligible(loc, action)
			postRoutes[[2]int{i, j}] = loc.DownloadPacingPost && eligibleRoutes[[2]int{i, j}]
			if err := validateDownloadPacingRoute(cfg, i, j, action); err != nil {
				return nil, err
			}
			proxyRoutes[[2]int{i, j}] = !loc.GRPC && action == router.ActionProxy
			if policy := namedPacingRoute(cfg, loc); policy != nil {
				namedRoutes[[2]int{i, j}] = policy
			}
		}
	}
	normal := rtr.For(addr)
	selected := rtr.ForPreselected(addr)
	if compression != nil {
		normal = compression(normal)
		selected = compression(selected)
	}
	eligible := func(r *http.Request) bool {
		serverIndex, locationIndex, ok := router.PreselectedLocation(r)
		if !ok {
			return false
		}
		if r.Method == http.MethodPost {
			return postRoutes[[2]int{serverIndex, locationIndex}]
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !websocketx.ValidExtendedRequest(r) {
			return false
		}
		return eligibleRoutes[[2]int{serverIndex, locationIndex}]
	}
	supported := func(r *http.Request) bool {
		hasPlugins, ok := router.PreselectedRouteHasPlugins(r)
		return ok && !hasPlugins
	}
	refuseSelected := func(w http.ResponseWriter, r *http.Request, err error) int {
		status := refuseDownloadPacingSelection(w, r, metrics, log, err)
		if status == http.StatusServiceUnavailable && errors.Is(err, downloadbudget.ErrTransition) {
			si, li, ok := router.PreselectedLocation(r)
			if !ok {
				route := middleware.UpstreamAttemptsFrom(r.Context()).Route
				si, li, ok = route.ServerIndex, route.LocationIndex, route.Recorded
			}
			if ok {
				if policy := namedRoutes[[2]int{si, li}]; policy != nil {
					middleware.SetPacingRouteBinding(r.Context(), "download", policy.downloadPool)
				}
			}
		}
		return status
	}
	deferTransition := rtr.PreselectFor(addr)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := router.PreselectedLocation(r); !ok {
			refuseDownloadPacingSelection(w, r, metrics, log, downloadbudget.ErrScopedTransition)
			return
		}
		ctx := middleware.WithPacingPreBodyRefusal(r.Context(), func(w http.ResponseWriter, r *http.Request) int {
			return refuseSelected(w, r, downloadbudget.ErrScopedTransition)
		})
		selected.ServeHTTP(w, r.WithContext(ctx))
	}))
	paced := rtr.PreselectFor(addr)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		selection, hasSelection := downloadbudget.SelectionFromContext(r.Context())
		var budget downloadbudget.PacingBudget
		var releaseSelected func()
		var admissionErr error
		if selection.Pacer != nil {
			budget = selection.Pacer
		} else if selection.Budget != nil {
			budget = selection.Budget
		}
		serverIndex, locationIndex, hasRoute := router.PreselectedLocation(r)
		if cfg.DownloadPacing != nil && cfg.DownloadPacing.Enabled && (subpools != nil || budget == nil) &&
			hasRoute && eligibleRoutes[[2]int{serverIndex, locationIndex}] {
			route := cfg.Servers[serverIndex].Locations[locationIndex]
			if policy := namedRoutes[[2]int{serverIndex, locationIndex}]; policy != nil && policy.refusal(r) != 0 {
				// The selected route owns named-pool protocol refusal, after
				// its ordinary security and admission policies have run.
				selected.ServeHTTP(w, r)
				return
			}
			if subpools != nil && route.DownloadPacingSubpool != "" && r.Method == http.MethodHead {
				if metrics != nil {
					metrics.ObserveDownloadPacingSelection("bypassed_head")
				}
				selected.ServeHTTP(w, r)
				return
			}
			pacingMethod := r.Method == http.MethodGet || r.Method == http.MethodHead ||
				(r.Method == http.MethodPost && postRoutes[[2]int{serverIndex, locationIndex}]) ||
				websocketx.ValidExtendedRequest(r)
			if pacingMethod {
				var err error
				var bindings *downloadbudget.PoolBindings
				if route.DownloadPacingSubpool != "" {
					bindings = downloadbudget.GenerationPoolBindingsFrom(r.Context()).Download
				}
				if subpools != nil && route.DownloadPacingSubpool != "" && (r.Method == http.MethodGet || r.Method == http.MethodPost) {
					budget, releaseSelected, err = subpools.SelectResponseFromBindings(route.DownloadPacingSubpool, bindings)
					if releaseSelected != nil {
						defer releaseSelected()
					}
					if budget != nil && errors.Is(err, downloadbudget.ErrQueueFull) {
						admissionErr, err = err, nil
					}
				} else if subpools != nil && bindings != nil {
					budget, err = subpools.SelectFromBindings(route.DownloadPacingSubpool, bindings)
				} else {
					budget, err = selectDownloadPacingBudget(subpools, route)
				}
				if err != nil {
					if hasSelection && selection.Lease != nil {
						selection.Lease.Done()
					}
					if namedRoutes[[2]int{serverIndex, locationIndex}] != nil && route.DownloadPacingSubpool != "" {
						if errors.Is(err, downloadbudget.ErrUnknownSubpool) {
							err = downloadbudget.ErrTransition
						}
						ctx := middleware.WithPacingPreBodyRefusal(r.Context(), func(w http.ResponseWriter, r *http.Request) int {
							return refuseSelected(w, r, err)
						})
						selected.ServeHTTP(w, r.WithContext(ctx))
						return
					}
					middleware.SetPacingReason(r.Context(), "download_unavailable")
					w.Header().Set("Retry-After", "1")
					http.Error(w, "download pacing unavailable", http.StatusServiceUnavailable)
					return
				}
				if wrapBudget != nil {
					budget = wrapBudget(r, budget)
				}
				selection.Pacer = budget
				r = r.WithContext(downloadbudget.WithSelection(r.Context(), selection))
			}
		}
		if budget == nil {
			if hasSelection && selection.Err == nil && selection.Lease != nil {
				defer selection.Lease.Done()
			}
			if cfg.DownloadPacing != nil && cfg.DownloadPacing.Enabled && metrics != nil {
				metrics.ObserveDownloadPacingSelection("bypassed_scope")
			}
			selected.ServeHTTP(w, r)
			return
		}
		pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
			WriteTimeout: 24 * time.Hour, WaitTimeout: 24 * time.Hour,
			PostAdmissionTimeout:    100 * time.Millisecond,
			SelectionAdmissionError: admissionErr,
			ReleaseSelectedBudget:   releaseSelected,
			OnPostAdmissionRefusal: func(reason string) {
				metrics.ObserveDownloadPostAdmissionRefusal(reason)
			},
			OnFailure: func(reason, phase string) {
				metrics.ObserveDownloadPacingFailure(reason, phase)
			},
			OnRefusalError: func(err error) {
				if log != nil {
					log.Error("download pacing could not bound request cleanup", "error", err)
				}
			},
			PreserveServerDeadline: true,
			AllowHTTP1WebSocket:    true,
			AllowExtendedWebSocket: func(r *http.Request) bool {
				serverIndex, locationIndex, ok := router.PreselectedLocation(r)
				return ok && proxyRoutes[[2]int{serverIndex, locationIndex}]
			},
			OnSelection: func(event middleware.DownloadPacingSelection) {
				outcome := "unknown"
				switch event {
				case middleware.DownloadPacingSelected:
					if selection.Lease != nil {
						if subpools != nil {
							selection.Lease.MarkResponsePaced()
						} else if r.Method != http.MethodPost || selection.Pacer == nil {
							selection.Lease.Done()
						}
					}
					outcome = "selected"
				case middleware.DownloadPacingBypassedScope:
					outcome = "bypassed_scope"
				case middleware.DownloadPacingBypassedHEAD:
					outcome = "bypassed_head"
				case middleware.DownloadPacingBypassedExpect, middleware.DownloadPacingBypassedRequestBody,
					middleware.DownloadPacingBypassedUnverifiedFraming, middleware.DownloadPacingBypassedUpgrade,
					middleware.DownloadPacingBypassedGRPC:
					outcome = "bypassed_other"
				case middleware.DownloadPacingRejectedUnsupportedRequest:
					middleware.SetPacingReason(r.Context(), "download_unsupported_request")
					outcome = "rejected_request"
				case middleware.DownloadPacingRejectedUnsupportedRoute:
					middleware.SetPacingReason(r.Context(), "download_unsupported_route")
					outcome = "rejected_route"
				case middleware.DownloadPacingRejectedUnsupportedDeadline:
					middleware.SetPacingReason(r.Context(), "download_unsupported_deadline")
					outcome = "rejected_deadline"
				case middleware.DownloadPacingRejectedUnavailableBudget:
					middleware.SetPacingReason(r.Context(), "download_unavailable")
					outcome = "rejected_budget"
				}
				metrics.ObserveDownloadPacingSelection(outcome)
			},
			RouteEligible:        eligible,
			RouteSupported:       supported,
			RouteGETAdmission:    subpools != nil,
			ConfiguredBurstFloor: subpools != nil,
			HTTP3Eligible:        eligible,
			HTTP3Contract:        &middleware.DownloadPacingHTTP3Contract{ConfiguredBurst: budget.Snapshot().Policy.Burst},
		})
		if err != nil {
			if log != nil {
				log.Error("download pacing initialization failed", "error", err)
			}
			http.Error(w, "download pacing unavailable", http.StatusServiceUnavailable)
			return
		}
		pacing(selected).ServeHTTP(w, r)
	}))
	refuseGETStart := func(w http.ResponseWriter, r *http.Request, err error) {
		refuseSelected(w, r, err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		selection, _ := downloadbudget.SelectionFromContext(r.Context())
		if errors.Is(selection.Err, downloadbudget.ErrScopedTransition) {
			deferTransition.ServeHTTP(w, r)
			return
		}
		if selection.Lease != nil {
			defer selection.Lease.Done()
			if subpools != nil && r.Method == http.MethodGet {
				r = r.WithContext(middleware.WithDownloadGETStart(r.Context(), selection.Lease, refuseGETStart))
			} else if err := selection.Lease.Begin(); err != nil {
				deferTransition.ServeHTTP(w, r)
				return
			}
		}
		if selection.Budget == nil && selection.Pacer == nil &&
			(cfg.DownloadPacing == nil || !cfg.DownloadPacing.Enabled) {
			normal.ServeHTTP(w, r)
			return
		}
		paced.ServeHTTP(w, r)
	}), nil
}
