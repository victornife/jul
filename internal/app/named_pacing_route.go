// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"jul/internal/config"
	"jul/internal/middleware"
)

type namedPacingPolicy struct {
	upload  bool
	methods []string
	allow   string
}

func namedPacingRoute(c *config.Config, loc config.LocationConfig) *namedPacingPolicy {
	methods := config.NamedPacingMethods(c, loc)
	if methods == nil {
		return nil
	}
	return &namedPacingPolicy{
		upload:  c.UploadPacing != nil && c.UploadPacing.Enabled && loc.UploadPacingSubpool != "",
		methods: methods, allow: strings.Join(methods, ", "),
	}
}

func (p *namedPacingPolicy) refusal(r *http.Request) int {
	switch {
	case !slices.Contains(p.methods, r.Method):
		return http.StatusMethodNotAllowed
	case middleware.NamedPacingModeUnsupported(r):
		return http.StatusServiceUnavailable
	}
	return 0
}

func (p *namedPacingPolicy) guard(next http.Handler, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status := p.refusal(r)
		if status != 0 {
			p.refuse(w, r, status, log)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (p *namedPacingPolicy) beforeBody(inspection, paced http.Handler, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status := p.refusal(r)
		if status == 0 {
			paced.ServeHTTP(w, r)
			return
		}
		ctx := middleware.WithPacingPreBodyRefusal(r.Context(), func(w http.ResponseWriter, r *http.Request) int {
			p.refuse(w, r, status, log)
			return status
		})
		inspection.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (p *namedPacingPolicy) refuse(w http.ResponseWriter, r *http.Request, status int, log *slog.Logger) {
	direction := "download"
	if p.upload {
		direction = "upload"
	}
	reason := "_unsupported_request"
	if status == http.StatusMethodNotAllowed {
		w.Header().Set("Allow", p.allow)
		reason = "_unsupported_method"
	}
	middleware.SetPacingReason(r.Context(), direction+reason)
	if err := middleware.BoundPacingRefusalCleanup(w, r); err != nil {
		if log != nil {
			log.Error("named pacing could not bound request cleanup", "error", err)
		}
		panic(http.ErrAbortHandler)
	}
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(status)
}
