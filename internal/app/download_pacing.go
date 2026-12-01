// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"context"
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

type downloadPacingBudgetKey struct{}

func validateDownloadPacingRoute(cfg *config.Config, i, j int, action string) error {
	if cfg.DownloadPacing == nil || !cfg.DownloadPacing.Enabled {
		return nil
	}
	server, loc := cfg.Servers[i], cfg.Servers[i].Locations[j]
	if !loc.GRPC && (action == router.ActionStatic || action == router.ActionProxy) &&
		(len(server.Plugins) > 0 || len(loc.Plugins) > 0 || loc.Plugin != "") {
		return fmt.Errorf("download pacing route %d/%d: plugins are not supported on eligible static or proxy routes", i, j)
	}
	return nil
}

func validateDownloadPacingRoutes(cfg *config.Config) error {
	if cfg.DownloadPacing == nil || !cfg.DownloadPacing.Enabled {
		return nil
	}
	for i, server := range cfg.Servers {
		for j, loc := range server.Locations {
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

func downloadPacingFence(manager *downloadbudget.Manager, metrics *observability.Metrics) middleware.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			budget, unpaced, err := manager.Select()
			if err != nil {
				if verifier := middleware.ClientCertVerifierFrom(r.Context()); verifier != nil {
					if _, err := verifier(r.TLS, false); err != nil {
						http.Error(w, "client certificate required", http.StatusForbidden)
						return
					}
				}
				message := "download pacing unavailable"
				if metrics != nil {
					outcome := "rejected_budget"
					if errors.Is(err, downloadbudget.ErrTransition) {
						outcome = "rejected_transition"
					}
					metrics.ObserveDownloadPacingSelection(outcome)
				}
				if errors.Is(err, downloadbudget.ErrTransition) {
					message = "download pacing transition unavailable"
				}
				if !errors.Is(err, downloadbudget.ErrClosed) {
					w.Header().Set("Retry-After", "1")
				}
				http.Error(w, message, http.StatusServiceUnavailable)
				return
			}
			if budget != nil {
				ctx := context.WithValue(r.Context(), downloadPacingBudgetKey{}, budget)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
			defer unpaced.Done()
			next.ServeHTTP(w, r)
		})
	}
}

func downloadPacingHandler(rtr *router.Router, addr string, cfg *config.Config, compression middleware.Middleware, log *slog.Logger, metrics *observability.Metrics) (http.Handler, error) {
	eligibleRoutes := make(map[[2]int]bool)
	proxyRoutes := make(map[[2]int]bool)
	for i, server := range cfg.Servers {
		for j, loc := range server.Locations {
			action, err := router.ActionOf(loc)
			if err != nil {
				return nil, fmt.Errorf("download pacing route %d/%d: %w", i, j, err)
			}
			eligibleRoutes[[2]int{i, j}] = !loc.GRPC && (action == router.ActionStatic || action == router.ActionProxy)
			if err := validateDownloadPacingRoute(cfg, i, j, action); err != nil {
				return nil, err
			}
			proxyRoutes[[2]int{i, j}] = !loc.GRPC && action == router.ActionProxy
		}
	}
	normal := rtr.For(addr)
	selected := rtr.ForPreselected(addr)
	if compression != nil {
		normal = compression(normal)
		selected = compression(selected)
	}
	eligible := func(r *http.Request) bool {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !websocketx.ValidExtendedRequest(r) {
			return false
		}
		serverIndex, locationIndex, ok := router.PreselectedLocation(r)
		return ok && eligibleRoutes[[2]int{serverIndex, locationIndex}]
	}
	supported := func(r *http.Request) bool {
		hasPlugins, ok := router.PreselectedRouteHasPlugins(r)
		return ok && !hasPlugins
	}
	paced := rtr.PreselectFor(addr)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		budget, _ := r.Context().Value(downloadPacingBudgetKey{}).(*downloadbudget.Budget)
		pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
			WriteTimeout: 24 * time.Hour, WaitTimeout: 24 * time.Hour,
			PreserveServerDeadline: true,
			AllowHTTP1WebSocket:    true,
			AllowExtendedWebSocket: func(r *http.Request) bool {
				serverIndex, locationIndex, ok := router.PreselectedLocation(r)
				return ok && proxyRoutes[[2]int{serverIndex, locationIndex}]
			},
			OnSelection: func(selection middleware.DownloadPacingSelection) {
				outcome := "unknown"
				switch selection {
				case middleware.DownloadPacingSelected:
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
					outcome = "rejected_request"
				case middleware.DownloadPacingRejectedUnsupportedRoute:
					outcome = "rejected_route"
				case middleware.DownloadPacingRejectedUnsupportedDeadline:
					outcome = "rejected_deadline"
				case middleware.DownloadPacingRejectedUnavailableBudget:
					outcome = "rejected_budget"
				}
				metrics.ObserveDownloadPacingSelection(outcome)
			},
			RouteEligible:  eligible,
			RouteSupported: supported,
			HTTP3Eligible:  eligible,
			HTTP3Contract:  &middleware.DownloadPacingHTTP3Contract{ConfiguredBurst: budget.Snapshot().Policy.Burst},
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
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Context().Value(downloadPacingBudgetKey{}) == nil {
			normal.ServeHTTP(w, r)
			return
		}
		paced.ServeHTTP(w, r)
	}), nil
}
