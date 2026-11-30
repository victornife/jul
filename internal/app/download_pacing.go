// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"log/slog"
	"net/http"

	"jul/internal/downloadbudget"
	"jul/internal/middleware"
)

func downloadPacingFence(manager *downloadbudget.Manager, log *slog.Logger) middleware.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			budget, unpaced, err := manager.Select()
			if err != nil {
				w.Header().Set("Retry-After", "1")
				http.Error(w, "download pacing transition unavailable", http.StatusServiceUnavailable)
				return
			}
			if budget != nil {
				if log != nil {
					log.Error("download pacing budget active without serving integration")
				}
				http.Error(w, "download pacing unavailable", http.StatusServiceUnavailable)
				return
			}
			defer unpaced.Done()
			next.ServeHTTP(w, r)
		})
	}
}
